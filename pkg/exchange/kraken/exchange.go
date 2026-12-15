package kraken

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"

	"github.com/c9s/bbgo/pkg/exchange/kraken/krakenapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

const (
	ID = types.ExchangeKraken

	// PlatformToken is KFEE, Kraken's fee credit asset. Kraken has no exchange token; fees are
	// charged in the quote currency, and KFEE credits, where held, are spent first.
	PlatformToken = "KFEE"

	// historyWindow is the widest time range one history query covers. The history endpoints
	// return the newest entries first, so the whole range has to be paged through to find the
	// oldest ones; capping the range keeps each query bounded. The batch queries move on by
	// 24 hours when a window is empty.
	historyWindow = 24 * time.Hour

	// historyPageSize is the page size of TradesHistory, its maximum.
	historyPageSize = 100

	// maxHistoryPages caps the number of pages one history query reads.
	maxHistoryPages = 50

	// queryTradesBatchSize is the maximum number of txids of one QueryTrades request.
	queryTradesBatchSize = 20

	// depthCount is the depth QueryDepth asks for, the maximum.
	depthCount = 500
)

var log = logrus.WithFields(logrus.Fields{"exchange": ID})

// orderRateLimiter keeps the order calls under the per-pair rate counter of the matching
// engine. The counter has a threshold of 60 decaying by 1 per second on the Starter tier,
// higher on the others; an order adds 1 and a cancel up to 8 depending on the order's age.
// This is a conservative approximation shared by all pairs, so that a burst does not run into
// "EOrder:Rate limit exceeded".
var orderRateLimiter = rate.NewLimiter(rate.Limit(1), 20)

// interface implementations, checked at compile time
var (
	_ types.Exchange                    = (*Exchange)(nil)
	_ types.ExchangeOrderQueryService   = (*Exchange)(nil)
	_ types.ExchangeTradeHistoryService = (*Exchange)(nil)
	_ types.ExchangeDepthQueryService   = (*Exchange)(nil)
	_ types.CustomIntervalProvider      = (*Exchange)(nil)
)

type Exchange struct {
	client *krakenapi.RestClient

	symbols *symbolRegistry

	// symbolsLoadMu serializes the loads of the symbol registry.
	symbolsLoadMu sync.Mutex
}

func New(key, secret string) (*Exchange, error) {
	client := krakenapi.NewClient()

	if len(key) > 0 && len(secret) > 0 {
		if err := client.Auth(key, secret); err != nil {
			return nil, err
		}
	}

	return &Exchange{
		client:  client,
		symbols: newSymbolRegistry(),
	}, nil
}

func (e *Exchange) Name() types.ExchangeName {
	return types.ExchangeKraken
}

func (e *Exchange) PlatformFeeCurrency() string {
	return PlatformToken
}

// GetClient exposes the underlying REST client for callers that need the raw API.
func (e *Exchange) GetClient() *krakenapi.RestClient {
	return e.client
}

// NewStream returns the WebSocket v2 stream.
func (e *Exchange) NewStream() types.Stream {
	return NewStream(e, e.client)
}

func (e *Exchange) SupportedInterval() map[types.Interval]int {
	return SupportedIntervals
}

func (e *Exchange) IsSupportedInterval(interval types.Interval) bool {
	_, ok := SupportedIntervals[interval]
	return ok
}

// loadSymbols reads AssetPairs and Assets with both namings and rebuilds the symbol registry.
// It returns the AssetPairs response with the display names.
func (e *Exchange) loadSymbols(ctx context.Context) (krakenapi.AssetPairMap, error) {
	displayPairs, err := e.client.NewGetAssetPairsRequest().AssetVersion(krakenapi.AssetVersionDisplay).Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("kraken: query asset pairs: %w", err)
	}

	internalPairs, err := e.client.NewGetAssetPairsRequest().Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("kraken: query asset pairs: %w", err)
	}

	displayAssets, err := e.client.NewGetAssetsRequest().AssetVersion(krakenapi.AssetVersionDisplay).Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("kraken: query assets: %w", err)
	}

	internalAssets, err := e.client.NewGetAssetsRequest().Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("kraken: query assets: %w", err)
	}

	e.symbols.update(displayPairs, internalPairs, displayAssets, internalAssets)
	return displayPairs, nil
}

// ensureSymbols loads the symbol registry if it has not been loaded yet. Every call that
// converts a symbol or an asset name goes through it, so the exchange works without a prior
// QueryMarkets.
func (e *Exchange) ensureSymbols(ctx context.Context) error {
	if e.symbols.loaded() {
		return nil
	}

	e.symbolsLoadMu.Lock()
	defer e.symbolsLoadMu.Unlock()

	if e.symbols.loaded() {
		return nil
	}

	_, err := e.loadSymbols(ctx)
	return err
}

func (e *Exchange) lookup(ctx context.Context, symbol string) (pairNames, error) {
	if err := e.ensureSymbols(ctx); err != nil {
		return pairNames{}, err
	}

	return e.symbols.lookup(symbol)
}

// QueryMarkets returns the spot markets, and refreshes the symbol registry.
func (e *Exchange) QueryMarkets(ctx context.Context) (types.MarketMap, error) {
	e.symbolsLoadMu.Lock()
	displayPairs, err := e.loadSymbols(ctx)
	e.symbolsLoadMu.Unlock()
	if err != nil {
		return nil, err
	}

	markets := types.MarketMap{}
	for display, p := range displayPairs {
		if !isSpotCurrencyPair(p) {
			continue
		}

		symbol, err := e.symbols.toGlobalSymbol(display)
		if err != nil {
			continue
		}

		names, err := e.symbols.lookup(symbol)
		if err != nil {
			continue
		}

		markets[symbol] = toGlobalMarket(names, p)
	}

	return markets, nil
}

func (e *Exchange) QueryTicker(ctx context.Context, symbol string) (*types.Ticker, error) {
	names, err := e.lookup(ctx, symbol)
	if err != nil {
		return nil, err
	}

	tickers, err := e.client.NewGetTickerRequest().
		Pair(names.Display).
		AssetVersion(krakenapi.AssetVersionDisplay).
		Do(ctx)
	if err != nil {
		return nil, err
	}

	t, ok := tickers[names.Display]
	if !ok {
		return nil, fmt.Errorf("kraken: ticker of %s not found in the response", names.Display)
	}

	ticker := toGlobalTicker(t)
	return &ticker, nil
}

// QueryTickers returns the tickers of the given symbols, or of every spot pair when no symbol
// is given.
func (e *Exchange) QueryTickers(ctx context.Context, symbols ...string) (map[string]types.Ticker, error) {
	if err := e.ensureSymbols(ctx); err != nil {
		return nil, err
	}

	req := e.client.NewGetTickerRequest().AssetVersion(krakenapi.AssetVersionDisplay)
	if len(symbols) > 0 {
		pairs := make([]string, 0, len(symbols))
		for _, symbol := range symbols {
			names, err := e.symbols.lookup(symbol)
			if err != nil {
				return nil, err
			}

			pairs = append(pairs, names.Display)
		}

		req.Pair(strings.Join(pairs, ","))
	}

	tickers, err := req.Do(ctx)
	if err != nil {
		return nil, err
	}

	out := make(map[string]types.Ticker, len(tickers))
	for pair, t := range tickers {
		symbol, err := e.symbols.toGlobalSymbol(pair)
		if err != nil {
			// not a spot currency pair, e.g. a tokenized asset
			continue
		}

		out[symbol] = toGlobalTicker(t)
	}

	return out, nil
}

// QueryKLines returns the candles of the given range.
//
// Kraken only serves the 720 most recent candles of an interval: a range older than that
// returns nothing. The newest candle is the current one, returned with Closed = false.
func (e *Exchange) QueryKLines(
	ctx context.Context, symbol string, interval types.Interval, options types.KLineQueryOptions,
) ([]types.KLine, error) {
	localInterval, err := toLocalInterval(interval)
	if err != nil {
		return nil, err
	}

	names, err := e.lookup(ctx, symbol)
	if err != nil {
		return nil, err
	}

	req := e.client.NewGetOHLCRequest(names.Display).
		Interval(localInterval).
		AssetVersion(krakenapi.AssetVersionDisplay)
	if options.StartTime != nil {
		req.Since(*options.StartTime)
	}

	result, err := req.Do(ctx)
	if err != nil {
		return nil, err
	}

	var klines []types.KLine
	for i, candle := range result.Candles {
		start := candle.Time.Time()
		if options.StartTime != nil && start.Before(*options.StartTime) {
			continue
		}

		if options.EndTime != nil && start.After(*options.EndTime) {
			continue
		}

		closed := i < len(result.Candles)-1
		klines = append(klines, toGlobalKLine(symbol, interval, candle, closed))
	}

	if options.Limit > 0 && len(klines) > options.Limit {
		if options.StartTime != nil {
			klines = klines[:options.Limit]
		} else {
			klines = klines[len(klines)-options.Limit:]
		}
	}

	return klines, nil
}

func (e *Exchange) QueryDepth(ctx context.Context, symbol string) (types.SliceOrderBook, int64, error) {
	names, err := e.lookup(ctx, symbol)
	if err != nil {
		return types.SliceOrderBook{}, 0, err
	}

	depths, err := e.client.NewGetDepthRequest(names.Display).
		Count(depthCount).
		AssetVersion(krakenapi.AssetVersionDisplay).
		Do(ctx)
	if err != nil {
		return types.SliceOrderBook{}, 0, err
	}

	depth, ok := depths[names.Display]
	if !ok {
		return types.SliceOrderBook{}, 0, fmt.Errorf("kraken: depth of %s not found in the response", names.Display)
	}

	book := types.SliceOrderBook{Symbol: symbol, Time: time.Now()}
	for _, level := range depth.Bids {
		book.Bids = append(book.Bids, types.PriceVolume{Price: level.Price, Volume: level.Volume})
	}

	for _, level := range depth.Asks {
		book.Asks = append(book.Asks, types.PriceVolume{Price: level.Price, Volume: level.Volume})
	}

	// the REST depth has no update id; the WebSocket book carries a checksum instead
	return book, 0, nil
}

func (e *Exchange) QueryAccount(ctx context.Context) (*types.Account, error) {
	balances, err := e.QueryAccountBalances(ctx)
	if err != nil {
		return nil, err
	}

	account := types.NewAccount()
	account.UpdateBalances(balances)
	return account, nil
}

func (e *Exchange) QueryAccountBalances(ctx context.Context) (types.BalanceMap, error) {
	if err := e.ensureSymbols(ctx); err != nil {
		return nil, err
	}

	balances, err := e.client.NewGetBalanceExRequest().Do(ctx)
	if err != nil {
		return nil, err
	}

	return toGlobalBalances(e.symbols, balances), nil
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

// SubmitOrder places a spot order.
//
// Every order carries the fciq flag, so that the fee is charged in the quote currency on both
// sides; Kraken would otherwise charge the fee of a sell in the base currency.
func (e *Exchange) SubmitOrder(ctx context.Context, order types.SubmitOrder) (*types.Order, error) {
	req, err := e.newAddOrderRequest(ctx, order)
	if err != nil {
		return nil, err
	}

	if err := orderRateLimiter.Wait(ctx); err != nil {
		return nil, fmt.Errorf("kraken: order rate limiter wait error: %w", err)
	}

	resp, err := req.Do(ctx)
	if err != nil {
		return nil, err
	}

	if len(resp.TxID) == 0 {
		return nil, fmt.Errorf("kraken: AddOrder returned no order id: %s", resp.Description.Order)
	}

	txID := resp.TxID[0]
	now := types.Time(time.Now())
	return &types.Order{
		SubmitOrder:  order,
		Exchange:     types.ExchangeKraken,
		OrderID:      hashStringID(txID),
		UUID:         txID,
		Status:       types.OrderStatusNew,
		IsWorking:    true,
		CreationTime: now,
		UpdateTime:   now,
	}, nil
}

// newAddOrderRequest converts the order into an AddOrder request.
func (e *Exchange) newAddOrderRequest(ctx context.Context, order types.SubmitOrder) (*krakenapi.AddOrderRequest, error) {
	names, err := e.lookup(ctx, order.Symbol)
	if err != nil {
		return nil, err
	}

	side, err := toLocalSide(order.Side)
	if err != nil {
		return nil, err
	}

	if order.Quantity.Sign() <= 0 {
		return nil, fmt.Errorf("kraken: invalid order quantity %s", order.Quantity)
	}

	req := e.client.NewAddOrderRequest().
		Pair(names.AltName).
		Side(side).
		Volume(formatQuantity(order, order.Quantity))

	flags := []string{"fciq"}

	switch order.Type {
	case types.OrderTypeLimit, types.OrderTypeLimitMaker:
		req.OrderType(krakenapi.OrderTypeLimit)
		req.Price(formatPrice(order, order.Price))

		if order.Type == types.OrderTypeLimitMaker {
			flags = append(flags, krakenapi.OrderFlagPost)
		}

		switch order.TimeInForce {
		case types.TimeInForceIOC:
			req.TimeInForce(krakenapi.TimeInForceIOC)
		case types.TimeInForceFOK:
			req.TimeInForce(krakenapi.TimeInForceFOK)
		case "", types.TimeInForceGTC:
		default:
			return nil, fmt.Errorf("kraken: unsupported time in force %q", order.TimeInForce)
		}

	case types.OrderTypeMarket:
		req.OrderType(krakenapi.OrderTypeMarket)

	case types.OrderTypeStopLimit:
		// price is the trigger price, price2 the limit price
		req.OrderType(krakenapi.OrderTypeStopLossLimit)
		req.Price(formatPrice(order, order.StopPrice))
		req.Price2(formatPrice(order, order.Price))

	case types.OrderTypeStopMarket:
		req.OrderType(krakenapi.OrderTypeStopLoss)
		req.Price(formatPrice(order, order.StopPrice))

	default:
		return nil, fmt.Errorf("kraken: unsupported order type %q", order.Type)
	}

	req.OrderFlags(strings.Join(flags, ","))

	if order.ClientOrderID != "" {
		if err := validateClientOrderID(order.ClientOrderID); err != nil {
			return nil, err
		}

		req.ClientOrderID(order.ClientOrderID)
	}

	return req, nil
}

// toGlobalOrders converts orders, skipping the ones of pairs that are not spot currency pairs,
// and keeping only the given symbol when it is not empty.
func (e *Exchange) toGlobalOrders(orders []krakenapi.Order, symbol string) []types.Order {
	out := make([]types.Order, 0, len(orders))
	for _, o := range orders {
		orderSymbol, err := e.symbols.toGlobalSymbol(o.Description.Pair)
		if err != nil {
			log.WithError(err).Debugf("skip order %s", o.TxID)
			continue
		}

		if symbol != "" && orderSymbol != symbol {
			continue
		}

		out = append(out, toGlobalOrder(orderSymbol, o))
	}

	return out
}

// QueryOpenOrders returns the open orders of a symbol. OpenOrders has no pair filter, so the
// open orders of all pairs are queried and filtered here.
func (e *Exchange) QueryOpenOrders(ctx context.Context, symbol string) ([]types.Order, error) {
	if err := e.ensureSymbols(ctx); err != nil {
		return nil, err
	}

	resp, err := e.client.NewGetOpenOrdersRequest().Do(ctx)
	if err != nil {
		return nil, err
	}

	orders := e.toGlobalOrders(resp.Open.Orders(), symbol)
	sort.Slice(orders, func(i, j int) bool {
		return orders[i].CreationTime.Before(orders[j].CreationTime.Time())
	})

	return orders, nil
}

// CancelOrders cancels the orders one by one, by order id when it is known and by client order
// id otherwise.
func (e *Exchange) CancelOrders(ctx context.Context, orders ...types.Order) error {
	var errs []error
	for _, o := range orders {
		req := e.client.NewCancelOrderRequest()
		switch {
		case o.UUID != "":
			req.TxID(o.UUID)
		case o.ClientOrderID != "":
			req.ClientOrderID(o.ClientOrderID)
		default:
			errs = append(errs, fmt.Errorf("kraken: order %d has neither an order id nor a client order id", o.OrderID))
			continue
		}

		if err := orderRateLimiter.Wait(ctx); err != nil {
			return fmt.Errorf("kraken: order rate limiter wait error: %w", err)
		}

		if _, err := req.Do(ctx); err != nil {
			errs = append(errs, fmt.Errorf("kraken: cancel order %s: %w", orderRef(o), err))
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

// CancelReplace falls back to cancel-then-create. Kraken has a native AmendOrder, which keeps
// the queue priority when only the quantity shrinks; it is not used yet.
func (e *Exchange) CancelReplace(
	ctx context.Context, cancelReplaceMode types.CancelReplaceModeType, order types.Order,
) (*types.Order, error) {
	_ = cancelReplaceMode
	return types.CancelReplaceByCancelAndCreate(ctx, e, order)
}

// orderTxID returns the Kraken order id of a query. bbgo keeps it in OrderUUID; OrderID is
// accepted too when it is a Kraken id rather than the numeric hash.
func orderTxID(q types.OrderQuery) string {
	if q.OrderUUID != "" {
		return q.OrderUUID
	}

	if strings.Contains(q.OrderID, "-") {
		return q.OrderID
	}

	return ""
}

// queryOrder returns the order of a query, with its trade ids when withTrades is set.
//
// An order is looked up by its order id with QueryOrders. Without one, the client order id is
// looked up among the open orders, then among the closed orders.
func (e *Exchange) queryOrder(ctx context.Context, q types.OrderQuery, withTrades bool) (*krakenapi.Order, error) {
	if txID := orderTxID(q); txID != "" {
		orders, err := e.client.NewQueryOrdersRequest(txID).Trades(withTrades).Do(ctx)
		if err != nil {
			return nil, err
		}

		o, ok := orders[txID]
		if !ok {
			return nil, fmt.Errorf("kraken: order %s not found", txID)
		}

		o.TxID = txID
		return &o, nil
	}

	if q.ClientOrderID == "" {
		return nil, errors.New("kraken: an order query needs an order id or a client order id")
	}

	open, err := e.client.NewGetOpenOrdersRequest().ClientOrderID(q.ClientOrderID).Trades(withTrades).Do(ctx)
	if err != nil {
		return nil, err
	}

	if orders := open.Open.Orders(); len(orders) > 0 {
		return &orders[0], nil
	}

	closed, err := e.client.NewGetClosedOrdersRequest().ClientOrderID(q.ClientOrderID).Trades(withTrades).Do(ctx)
	if err != nil {
		return nil, err
	}

	if orders := closed.Closed.Orders(); len(orders) > 0 {
		return &orders[0], nil
	}

	return nil, fmt.Errorf("kraken: order with client order id %s not found", q.ClientOrderID)
}

func (e *Exchange) QueryOrder(ctx context.Context, q types.OrderQuery) (*types.Order, error) {
	if err := e.ensureSymbols(ctx); err != nil {
		return nil, err
	}

	o, err := e.queryOrder(ctx, q, false)
	if err != nil {
		return nil, err
	}

	symbol, err := e.symbols.toGlobalSymbol(o.Description.Pair)
	if err != nil {
		return nil, err
	}

	order := toGlobalOrder(symbol, *o)
	return &order, nil
}

// QueryOrderTrades returns the trades of an order: its trade ids come from QueryOrders, and the
// trades from QueryTrades, 20 at a time.
func (e *Exchange) QueryOrderTrades(ctx context.Context, q types.OrderQuery) ([]types.Trade, error) {
	if err := e.ensureSymbols(ctx); err != nil {
		return nil, err
	}

	o, err := e.queryOrder(ctx, q, true)
	if err != nil {
		return nil, err
	}

	var trades []types.Trade
	for start := 0; start < len(o.Trades); start += queryTradesBatchSize {
		end := start + queryTradesBatchSize
		if end > len(o.Trades) {
			end = len(o.Trades)
		}

		resp, err := e.client.NewQueryTradesRequest(strings.Join(o.Trades[start:end], ",")).Do(ctx)
		if err != nil {
			return nil, err
		}

		converted, err := e.toGlobalTrades(resp.Trades(), "")
		if err != nil {
			return nil, err
		}

		trades = append(trades, converted...)
	}

	sortTrades(trades)
	return trades, nil
}

// toGlobalTrades converts trades, keeping only the given symbol when it is not empty.
func (e *Exchange) toGlobalTrades(trades []krakenapi.Trade, symbol string) ([]types.Trade, error) {
	out := make([]types.Trade, 0, len(trades))
	for _, t := range trades {
		tradeSymbol, err := e.symbols.toGlobalSymbol(t.Pair)
		if err != nil {
			log.WithError(err).Debugf("skip trade %s", t.TxID)
			continue
		}

		if symbol != "" && tradeSymbol != symbol {
			continue
		}

		names, err := e.symbols.lookup(tradeSymbol)
		if err != nil {
			return nil, err
		}

		out = append(out, toGlobalTrade(names, t))
	}

	return out, nil
}

func sortTrades(trades []types.Trade) {
	sort.Slice(trades, func(i, j int) bool {
		if trades[i].Time.Equal(trades[j].Time.Time()) {
			return trades[i].ID < trades[j].ID
		}

		return trades[i].Time.Before(trades[j].Time.Time())
	})
}

// historyRange returns the range one history query covers: from since, at most historyWindow
// long, and never past until or now.
func historyRange(since, until *time.Time) (time.Time, time.Time) {
	now := time.Now()

	end := now
	if until != nil && until.Before(end) {
		end = *until
	}

	start := end.Add(-historyWindow)
	if since != nil {
		start = *since
	}

	if end.Sub(start) > historyWindow {
		end = start.Add(historyWindow)
	}

	return start, end
}

// QueryTrades returns the own trades of a symbol in [StartTime, EndTime], oldest first, at most
// Limit of them.
//
// TradesHistory returns the newest trades first and its start is exclusive, so the range is
// capped to historyWindow, paged through entirely, and sorted here. LastTradeID is not used:
// TradesHistory cannot combine it with a time range, and the time range takes priority.
func (e *Exchange) QueryTrades(ctx context.Context, symbol string, options *types.TradeQueryOptions) ([]types.Trade, error) {
	names, err := e.lookup(ctx, symbol)
	if err != nil {
		return nil, err
	}

	if options == nil {
		options = &types.TradeQueryOptions{}
	}

	start, end := historyRange(options.StartTime, options.EndTime)

	var trades []types.Trade
	var cursor string
	for page := 0; page < maxHistoryPages; page++ {
		req := e.client.NewGetTradesHistoryRequest().
			Pair(names.AltName).
			// start is exclusive and in whole seconds
			Start(start.Unix() - 1).
			End(end.Unix()).
			Limit(historyPageSize).
			WithCursor(true)
		if cursor != "" {
			req.Cursor(cursor)
		}

		resp, err := req.Do(ctx)
		if err != nil {
			return nil, err
		}

		converted, err := e.toGlobalTrades(resp.Trades.Trades(), symbol)
		if err != nil {
			return nil, err
		}

		trades = append(trades, converted...)

		if resp.Cursor == nil || resp.Cursor.Next == "" {
			break
		}

		cursor = resp.Cursor.Next
	}

	out := trades[:0]
	for _, t := range trades {
		tt := t.Time.Time()
		if tt.Before(start) || tt.After(end) {
			continue
		}

		out = append(out, t)
	}

	sortTrades(out)
	if options.Limit > 0 && int64(len(out)) > options.Limit {
		out = out[:options.Limit]
	}

	return out, nil
}

// QueryClosedOrders returns the closed, canceled and expired orders of a symbol in
// [since, until], oldest first.
//
// ClosedOrders has no pair filter and returns the newest orders first, so the range is capped
// to historyWindow, paged through entirely, and filtered and sorted here.
func (e *Exchange) QueryClosedOrders(
	ctx context.Context, symbol string, since, until time.Time, lastOrderID uint64,
) ([]types.Order, error) {
	_ = lastOrderID

	if err := e.ensureSymbols(ctx); err != nil {
		return nil, err
	}

	if _, err := e.symbols.lookup(symbol); err != nil {
		return nil, err
	}

	var untilPtr *time.Time
	if !until.IsZero() {
		untilPtr = &until
	}

	start, end := historyRange(&since, untilPtr)

	var orders []types.Order
	var cursor string
	for page := 0; page < maxHistoryPages; page++ {
		// Filter on the close time only: the default, "both", needs the open time in the
		// range too, so an order opened before the window and closed in it would never be
		// returned by any window of a sync.
		req := e.client.NewGetClosedOrdersRequest().
			Start(start.Unix() - 1).
			End(end.Unix()).
			CloseTime(krakenapi.ClosedOrdersTimeClose).
			WithCursor(true)
		if cursor != "" {
			req.Cursor(cursor)
		}

		resp, err := req.Do(ctx)
		if err != nil {
			return nil, err
		}

		orders = append(orders, e.toGlobalOrders(resp.Closed.Orders(), symbol)...)

		if resp.Cursor == nil || resp.Cursor.Next == "" {
			break
		}

		cursor = resp.Cursor.Next
	}

	sort.Slice(orders, func(i, j int) bool {
		return orders[i].UpdateTime.Before(orders[j].UpdateTime.Time())
	})

	return orders, nil
}
