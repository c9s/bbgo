package bullish

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"

	"github.com/c9s/bbgo/pkg/exchange/bullish/bullishapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

const (
	ID = types.ExchangeBullish

	// PlatformToken: Bullish has no exchange token, fees are charged in the traded assets.
	PlatformToken = ""

	// historyWindow is the widest time range one order or trade history request covers.
	historyWindow = 7 * 24 * time.Hour

	// historyRetention is how far back the history endpoints go.
	historyRetention = 90 * 24 * time.Hour

	// maxPages caps the pages one query reads, so that a cursor that never ends cannot loop
	// forever.
	maxPages = 100

	// defaultKLineLimit is the number of klines QueryKLines returns when no limit is given.
	defaultKLineLimit = 500
)

var log = logrus.WithFields(logrus.Fields{"exchange": ID})

// The rate limits are 50 requests per second per category and 500 per 10 seconds per IP, and
// a 429 blocks the IP for a minute. These limiters keep well below that.
var (
	orderRateLimiter = rate.NewLimiter(rate.Limit(20), 20)
	queryRateLimiter = rate.NewLimiter(rate.Limit(10), 10)
)

// interface implementations, checked at compile time
var (
	_ types.Exchange                    = (*Exchange)(nil)
	_ types.ExchangeOrderQueryService   = (*Exchange)(nil)
	_ types.ExchangeTradeHistoryService = (*Exchange)(nil)
	_ types.ExchangeDepthQueryService   = (*Exchange)(nil)
	_ types.CustomIntervalProvider      = (*Exchange)(nil)
)

type Exchange struct {
	client *bullishapi.RestClient

	// wsBaseURL is the WebSocket host of the environment
	wsBaseURL string

	// tradingAccountID is the trading account every private request is made for; it is
	// resolved on first use when it is not configured.
	tradingAccountID string
	accountMu        sync.Mutex
	accountResolved  bool

	// markets caches the spot markets, which the trade conversion needs for the fee
	// currency.
	marketsMu sync.Mutex
	markets   types.MarketMap

	// clientOrderIDs generates the numeric client order ids.
	clientOrderIDs clientOrderIDGenerator
}

// New returns the exchange for an HMAC api key. tradingAccountID selects the trading account;
// when it is empty, the primary trading account of the key is used.
func New(key, secret, tradingAccountID string) (*Exchange, error) {
	return newExchange(bullishapi.NewClient(), bullishapi.WebSocketBaseURL, key, secret, tradingAccountID)
}

// NewSandbox returns the exchange of the simnext sandbox, which needs a sandbox api key.
func NewSandbox(key, secret, tradingAccountID string) (*Exchange, error) {
	return newExchange(bullishapi.NewSandboxClient(), bullishapi.SandboxWebSocketBaseURL, key, secret, tradingAccountID)
}

func newExchange(client *bullishapi.RestClient, wsBaseURL, key, secret, tradingAccountID string) (*Exchange, error) {
	if len(key) > 0 && len(secret) > 0 {
		if err := client.Auth(key, secret); err != nil {
			return nil, err
		}
	}

	return &Exchange{
		client:           client,
		wsBaseURL:        wsBaseURL,
		tradingAccountID: strings.TrimSpace(tradingAccountID),
	}, nil
}

func (e *Exchange) Name() types.ExchangeName {
	return types.ExchangeBullish
}

func (e *Exchange) PlatformFeeCurrency() string {
	return PlatformToken
}

// GetClient exposes the underlying REST client for callers that need the raw API.
func (e *Exchange) GetClient() *bullishapi.RestClient {
	return e.client
}

// NewStream returns the WebSocket stream.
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

// TradingAccountID returns the trading account the exchange trades for, resolving it on first
// use: the configured one, or else the primary trading account of the api key. It also picks
// up the account's rate limit token.
func (e *Exchange) TradingAccountID(ctx context.Context) (string, error) {
	e.accountMu.Lock()
	defer e.accountMu.Unlock()

	if e.accountResolved {
		return e.tradingAccountID, nil
	}

	accounts, err := e.client.NewGetTradingAccountsRequest().Do(ctx)
	if err != nil {
		return "", fmt.Errorf("bullish: unable to query the trading accounts: %w", err)
	}

	account, err := selectTradingAccount(accounts, e.tradingAccountID)
	if err != nil {
		return "", err
	}

	e.tradingAccountID = account.TradingAccountID
	e.accountResolved = true
	if account.RateLimitToken != "" {
		e.client.SetRateLimitToken(account.RateLimitToken)
	}

	return e.tradingAccountID, nil
}

// selectTradingAccount returns the account with the configured id, or the primary account,
// or the only account.
func selectTradingAccount(accounts []bullishapi.TradingAccount, configured string) (*bullishapi.TradingAccount, error) {
	var ids []string
	for i, a := range accounts {
		ids = append(ids, a.TradingAccountID)
		if configured != "" && a.TradingAccountID == configured {
			return &accounts[i], nil
		}
	}

	if configured != "" {
		return nil, fmt.Errorf("bullish: trading account %s is not accessible with this api key (accounts: %s)",
			configured, strings.Join(ids, ", "))
	}

	for i, a := range accounts {
		if a.Primary() {
			return &accounts[i], nil
		}
	}

	if len(accounts) == 1 {
		return &accounts[0], nil
	}

	return nil, fmt.Errorf("bullish: no primary trading account, configure one of: %s", strings.Join(ids, ", "))
}

func (e *Exchange) QueryMarkets(ctx context.Context) (types.MarketMap, error) {
	markets, err := e.client.NewGetMarketsRequest().Do(ctx)
	if err != nil {
		return nil, err
	}

	out := types.MarketMap{}
	for _, m := range markets {
		if !isTradableSpotMarket(m) {
			continue
		}

		out[m.Symbol] = toGlobalMarket(m)
	}

	e.marketsMu.Lock()
	e.markets = out
	e.marketsMu.Unlock()

	return out, nil
}

// cachedMarket returns a spot market from the cache, without loading the markets. The stream
// uses it, since it must not make REST calls on its read loop.
func (e *Exchange) cachedMarket(symbol string) (types.Market, bool) {
	e.marketsMu.Lock()
	defer e.marketsMu.Unlock()

	m, ok := e.markets[symbol]
	return m, ok
}

// market returns a spot market from the cache, loading the markets when it is not there.
func (e *Exchange) market(ctx context.Context, symbol string) (types.Market, error) {
	e.marketsMu.Lock()
	m, ok := e.markets[symbol]
	e.marketsMu.Unlock()
	if ok {
		return m, nil
	}

	markets, err := e.QueryMarkets(ctx)
	if err != nil {
		return types.Market{}, err
	}

	m, ok = markets[symbol]
	if !ok {
		return types.Market{}, fmt.Errorf("bullish: %s is not a tradable spot market", symbol)
	}

	return m, nil
}

func (e *Exchange) QueryTicker(ctx context.Context, symbol string) (*types.Ticker, error) {
	if err := queryRateLimiter.Wait(ctx); err != nil {
		return nil, fmt.Errorf("bullish: query rate limiter wait error: %w", err)
	}

	tick, err := e.client.NewGetTickRequest(symbol).Do(ctx)
	if err != nil {
		return nil, err
	}

	ticker := toGlobalTicker(*tick)
	return &ticker, nil
}

// QueryTickers returns the tickers of the given symbols, or of every tradable spot market when
// none is given. Bullish serves one ticker per request.
func (e *Exchange) QueryTickers(ctx context.Context, symbols ...string) (map[string]types.Ticker, error) {
	if len(symbols) == 0 {
		markets, err := e.QueryMarkets(ctx)
		if err != nil {
			return nil, err
		}

		for symbol := range markets {
			symbols = append(symbols, symbol)
		}

		sort.Strings(symbols)
	}

	tickers := make(map[string]types.Ticker, len(symbols))
	for _, symbol := range symbols {
		ticker, err := e.QueryTicker(ctx, symbol)
		if err != nil {
			return nil, fmt.Errorf("bullish: query ticker %s: %w", symbol, err)
		}

		tickers[symbol] = *ticker
	}

	return tickers, nil
}

// QueryKLines returns the klines of [StartTime, EndTime], oldest first, at most Limit of them.
//
// The candle endpoint needs both bounds and returns the newest candles first, 100 per page.
// Without a start, the range ends at EndTime (or now) and covers Limit klines; without an end,
// it starts at StartTime and covers Limit klines.
func (e *Exchange) QueryKLines(
	ctx context.Context, symbol string, interval types.Interval, options types.KLineQueryOptions,
) ([]types.KLine, error) {
	bucket, err := toLocalTimeBucket(interval)
	if err != nil {
		return nil, err
	}

	limit := options.Limit
	if limit <= 0 {
		limit = defaultKLineLimit
	}

	now := time.Now()
	start, end := klineRange(interval, options.StartTime, options.EndTime, limit, now)
	if start.After(end) {
		return nil, nil
	}

	req := e.client.NewGetCandlesRequest(symbol, bucket).
		TimeRange(start, end).
		PageSize(bullishapi.PageSize100)

	var candles []bullishapi.Candle
	for page := 0; page < maxPages; page++ {
		if err := queryRateLimiter.Wait(ctx); err != nil {
			return nil, fmt.Errorf("bullish: query rate limiter wait error: %w", err)
		}

		resp, err := req.Do(ctx)
		if err != nil {
			return nil, err
		}

		candles = append(candles, resp.Data...)

		next := resp.Links.NextPage()
		if next == "" || len(resp.Data) == 0 {
			break
		}

		req.NextPage(next)
	}

	klines := make([]types.KLine, 0, len(candles))
	for _, c := range candles {
		t := c.CreatedAtTimestamp.Time()
		if t.Before(start) || t.After(end) {
			continue
		}

		klines = append(klines, toGlobalKLine(symbol, interval, c, now))
	}

	sort.Slice(klines, func(i, j int) bool {
		return klines[i].StartTime.Before(klines[j].StartTime.Time())
	})

	if len(klines) > limit {
		if options.StartTime != nil && options.EndTime == nil {
			klines = klines[:limit]
		} else {
			klines = klines[len(klines)-limit:]
		}
	}

	return klines, nil
}

// klineRange returns the range of kline open times a query covers.
func klineRange(interval types.Interval, startTime, endTime *time.Time, limit int, now time.Time) (time.Time, time.Time) {
	span := time.Duration(limit-1) * interval.Duration()

	switch {
	case startTime != nil && endTime != nil:
		return *startTime, *endTime
	case startTime != nil:
		end := startTime.Add(span)
		if end.After(now) {
			end = now
		}

		return *startTime, end
	default:
		end := now
		if endTime != nil {
			end = *endTime
		}

		return end.Add(-span).Truncate(interval.Duration()), end
	}
}

func (e *Exchange) QueryDepth(ctx context.Context, symbol string) (types.SliceOrderBook, int64, error) {
	if err := queryRateLimiter.Wait(ctx); err != nil {
		return types.SliceOrderBook{}, 0, fmt.Errorf("bullish: query rate limiter wait error: %w", err)
	}

	book, err := e.client.NewGetOrderBookRequest(symbol).Do(ctx)
	if err != nil {
		return types.SliceOrderBook{}, 0, err
	}

	return types.SliceOrderBook{
		Symbol: symbol,
		Time:   book.Timestamp.Time(),
		Bids:   toGlobalPriceLevels(book.Bids),
		Asks:   toGlobalPriceLevels(book.Asks),
	}, book.SequenceNumber, nil
}

func (e *Exchange) QueryAccount(ctx context.Context) (*types.Account, error) {
	balances, err := e.QueryAccountBalances(ctx)
	if err != nil {
		return nil, err
	}

	account := types.NewAccount()
	account.AccountType = types.AccountTypeSpot
	account.UpdateBalances(balances)
	return account, nil
}

func (e *Exchange) QueryAccountBalances(ctx context.Context) (types.BalanceMap, error) {
	accountID, err := e.TradingAccountID(ctx)
	if err != nil {
		return nil, err
	}

	accounts, err := e.client.NewGetAssetAccountsRequest(accountID).Do(ctx)
	if err != nil {
		return nil, err
	}

	return toGlobalBalances(accounts), nil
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

// SubmitOrder submits the order and returns it as acknowledged, with status NEW.
//
// Bullish only acknowledges an order command: the order is created asynchronously, and can
// still be rejected afterwards. Its fills and final state come from the stream or QueryOrder.
func (e *Exchange) SubmitOrder(ctx context.Context, order types.SubmitOrder) (*types.Order, error) {
	accountID, err := e.TradingAccountID(ctx)
	if err != nil {
		return nil, err
	}

	clientOrderID, err := e.clientOrderID(order.ClientOrderID)
	if err != nil {
		return nil, err
	}

	req, err := newCreateOrderRequest(e.client, accountID, order, clientOrderID)
	if err != nil {
		return nil, err
	}

	if err := orderRateLimiter.Wait(ctx); err != nil {
		return nil, fmt.Errorf("bullish: order rate limiter wait error: %w", err)
	}

	resp, err := req.Do(ctx)
	if err != nil {
		return nil, err
	}

	if resp.OrderID == "" {
		return nil, fmt.Errorf("bullish: the create order acknowledgement has no order id: %+v", resp)
	}

	now := time.Now()
	created := order
	created.ClientOrderID = clientOrderID
	return &types.Order{
		SubmitOrder:  created,
		Exchange:     types.ExchangeBullish,
		OrderID:      parseID(resp.OrderID),
		UUID:         resp.OrderID,
		Status:       types.OrderStatusNew,
		IsWorking:    true,
		CreationTime: types.Time(now),
		UpdateTime:   types.Time(now),
	}, nil
}

func newCreateOrderRequest(
	client *bullishapi.RestClient, accountID string, order types.SubmitOrder, clientOrderID string,
) (*bullishapi.CreateOrderRequest, error) {
	side, err := toLocalSide(order.Side)
	if err != nil {
		return nil, err
	}

	orderType, err := toLocalOrderType(order.Type)
	if err != nil {
		return nil, err
	}

	timeInForce, err := toLocalTimeInForce(order.TimeInForce)
	if err != nil {
		return nil, err
	}

	if order.Quantity.Sign() <= 0 {
		return nil, fmt.Errorf("bullish: order quantity must be positive, got %s", order.Quantity)
	}

	req := client.NewCreateOrderRequest(accountID).
		Symbol(order.Symbol).
		Side(side).
		OrderType(orderType).
		TimeInForce(timeInForce).
		Quantity(formatQuantity(order, order.Quantity)).
		ClientOrderID(clientOrderID)

	switch order.Type {
	case types.OrderTypeLimit, types.OrderTypeLimitMaker:
		if order.Price.Sign() <= 0 {
			return nil, fmt.Errorf("bullish: a %s order needs a price", order.Type)
		}

		req.Price(formatPrice(order, order.Price))

	case types.OrderTypeStopLimit:
		if order.Price.Sign() <= 0 || order.StopPrice.Sign() <= 0 {
			return nil, fmt.Errorf("bullish: a stop limit order needs a price and a stop price")
		}

		req.Price(formatPrice(order, order.Price))
		req.StopPrice(formatPrice(order, order.StopPrice))
	}

	return req, nil
}

// clientOrderID returns the client order id to submit: the given one, which Bullish requires
// to be a positive integer, or a generated one.
func (e *Exchange) clientOrderID(given string) (string, error) {
	if given == "" || given == types.NoClientOrderID {
		return strconv.FormatUint(e.clientOrderIDs.Next(), 10), nil
	}

	id, err := strconv.ParseInt(given, 10, 64)
	if err != nil || id <= 0 || strings.HasPrefix(given, "0") || strings.HasPrefix(given, "+") {
		return "", fmt.Errorf("bullish: client order id %q must be a positive 64-bit integer without leading zeros", given)
	}

	return given, nil
}

// clientOrderIDGenerator generates unique numeric client order ids from the clock in
// microseconds.
type clientOrderIDGenerator struct {
	mu   sync.Mutex
	last uint64
	now  func() time.Time
}

func (g *clientOrderIDGenerator) Next() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := time.Now
	if g.now != nil {
		now = g.now
	}

	id := uint64(now().UnixMicro())
	if id <= g.last {
		id = g.last + 1
	}

	g.last = id
	return id
}

// paginate reads the pages of a cursor paginated request, until the last page or maxPages.
func paginate[T any](
	ctx context.Context, fetch func(ctx context.Context, cursor string) ([]T, bullishapi.Links, error),
) ([]T, error) {
	var out []T
	cursor := ""
	for page := 0; page < maxPages; page++ {
		if err := queryRateLimiter.Wait(ctx); err != nil {
			return nil, fmt.Errorf("bullish: query rate limiter wait error: %w", err)
		}

		data, links, err := fetch(ctx, cursor)
		if err != nil {
			return nil, err
		}

		out = append(out, data...)

		next := links.NextPage()
		if next == "" || next == cursor || len(data) == 0 {
			return out, nil
		}

		cursor = next
	}

	log.Warnf("bullish: stopped paging after %d pages", maxPages)
	return out, nil
}

// QueryOpenOrders returns the open orders of a symbol.
//
// The order endpoint only covers the last 24 hours. Whether an order opened earlier and still
// open is returned is not documented; see doc/development/exchange-bullish.md.
func (e *Exchange) QueryOpenOrders(ctx context.Context, symbol string) ([]types.Order, error) {
	accountID, err := e.TradingAccountID(ctx)
	if err != nil {
		return nil, err
	}

	orders, err := paginate(ctx, func(ctx context.Context, cursor string) ([]bullishapi.Order, bullishapi.Links, error) {
		req := e.client.NewGetOrdersRequest(accountID).
			Symbol(symbol).
			Status(bullishapi.OrderStatusOpen).
			PageSize(bullishapi.PageSize100)
		if cursor != "" {
			req.NextPage(cursor)
		}

		resp, err := req.Do(ctx)
		if err != nil {
			return nil, bullishapi.Links{}, err
		}

		return resp.Data, resp.Links, nil
	})
	if err != nil {
		return nil, err
	}

	out := make([]types.Order, 0, len(orders))
	for _, o := range orders {
		out = append(out, toGlobalOrder(o))
	}

	return out, nil
}

// orderRef returns the Bullish order id of an order, or "" when only the client order id is
// known.
func orderRef(uuid string, orderID uint64) string {
	if uuid != "" {
		return uuid
	}

	if orderID != 0 {
		return strconv.FormatUint(orderID, 10)
	}

	return ""
}

func (e *Exchange) CancelOrders(ctx context.Context, orders ...types.Order) error {
	if len(orders) == 0 {
		return nil
	}

	accountID, err := e.TradingAccountID(ctx)
	if err != nil {
		return err
	}

	var errs []error
	for _, o := range orders {
		req := e.client.NewCancelOrderRequest(accountID, o.Symbol)

		ref := orderRef(o.UUID, o.OrderID)
		switch {
		case ref != "":
			req.OrderID(ref)
		case o.ClientOrderID != "":
			req.ClientOrderID(o.ClientOrderID)
		default:
			errs = append(errs, fmt.Errorf("bullish: cancel order: the order has neither an order id nor a client order id"))
			continue
		}

		if err := orderRateLimiter.Wait(ctx); err != nil {
			return fmt.Errorf("bullish: order rate limiter wait error: %w", err)
		}

		if _, err := req.Do(ctx); err != nil {
			id := ref
			if id == "" {
				id = o.ClientOrderID
			}

			errs = append(errs, fmt.Errorf("bullish: cancel order %s: %w", id, err))
		}
	}

	return errors.Join(errs...)
}

// CancelReplace falls back to cancel-then-create. Bullish has a native amend (V1AmendOrder)
// for unfilled GTC limit orders; it is not used yet.
func (e *Exchange) CancelReplace(
	ctx context.Context, cancelReplaceMode types.CancelReplaceModeType, order types.Order,
) (*types.Order, error) {
	_ = cancelReplaceMode
	return types.CancelReplaceByCancelAndCreate(ctx, e, order)
}

func (e *Exchange) queryOrder(ctx context.Context, q types.OrderQuery) (*bullishapi.Order, error) {
	accountID, err := e.TradingAccountID(ctx)
	if err != nil {
		return nil, err
	}

	if q.OrderUUID != "" || q.OrderID != "" {
		id := q.OrderUUID
		if id == "" {
			id = q.OrderID
		}

		return e.client.NewGetOrderRequest(accountID, id).Do(ctx)
	}

	if q.ClientOrderID != "" {
		return e.client.NewGetOrderByClientOrderIDRequest(accountID, q.ClientOrderID).Do(ctx)
	}

	return nil, fmt.Errorf("bullish: an order query needs an order id or a client order id")
}

func (e *Exchange) QueryOrder(ctx context.Context, q types.OrderQuery) (*types.Order, error) {
	order, err := e.queryOrder(ctx, q)
	if err != nil {
		return nil, err
	}

	o := toGlobalOrder(*order)
	return &o, nil
}

// QueryOrderTrades returns the trades of an order, oldest first: from the trades of the last
// 24 hours, then from the trade history.
func (e *Exchange) QueryOrderTrades(ctx context.Context, q types.OrderQuery) ([]types.Trade, error) {
	accountID, err := e.TradingAccountID(ctx)
	if err != nil {
		return nil, err
	}

	orderID := q.OrderUUID
	if orderID == "" {
		orderID = q.OrderID
	}

	if orderID == "" && q.ClientOrderID == "" {
		return nil, fmt.Errorf("bullish: an order query needs an order id or a client order id")
	}

	trades, err := paginate(ctx, func(ctx context.Context, cursor string) ([]bullishapi.Trade, bullishapi.Links, error) {
		req := e.client.NewGetTradesRequest(accountID).PageSize(bullishapi.PageSize100)
		if orderID != "" {
			req.OrderID(orderID)
		} else {
			req.ClientOrderID(q.ClientOrderID)
		}

		if q.Symbol != "" {
			req.Symbol(q.Symbol)
		}

		if cursor != "" {
			req.NextPage(cursor)
		}

		resp, err := req.Do(ctx)
		if err != nil {
			return nil, bullishapi.Links{}, err
		}

		return resp.Data, resp.Links, nil
	})
	if err != nil {
		return nil, err
	}

	if len(trades) == 0 {
		trades, err = paginate(ctx, func(ctx context.Context, cursor string) ([]bullishapi.Trade, bullishapi.Links, error) {
			req := e.client.NewGetTradeHistoryRequest(accountID).PageSize(bullishapi.PageSize100)
			if orderID != "" {
				req.OrderID(orderID)
			} else {
				req.ClientOrderID(q.ClientOrderID)
			}

			if cursor != "" {
				req.NextPage(cursor)
			}

			resp, err := req.Do(ctx)
			if err != nil {
				return nil, bullishapi.Links{}, err
			}

			return resp.Data, resp.Links, nil
		})
		if err != nil {
			return nil, err
		}
	}

	return e.toGlobalTrades(ctx, trades)
}

func (e *Exchange) toGlobalTrades(ctx context.Context, trades []bullishapi.Trade) ([]types.Trade, error) {
	out := make([]types.Trade, 0, len(trades))
	for _, t := range trades {
		market, err := e.market(ctx, t.Symbol)
		if err != nil {
			return nil, err
		}

		out = append(out, toGlobalTrade(t, market))
	}

	sortTrades(out)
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

// historyWindows splits [since, until] into the windows of at most historyWindow the history
// endpoints accept, oldest first, within the retention period. A zero until means now.
func historyWindows(since, until, now time.Time) [][2]time.Time {
	if until.IsZero() || until.After(now) {
		until = now
	}

	if oldest := now.Add(-historyRetention); since.Before(oldest) {
		since = oldest
	}

	var windows [][2]time.Time
	for start := since; start.Before(until); start = start.Add(historyWindow) {
		end := start.Add(historyWindow)
		if end.After(until) {
			end = until
		}

		windows = append(windows, [2]time.Time{start, end})
	}

	return windows
}

// QueryTrades returns the trades of a symbol from StartTime, oldest first, at most Limit of
// them.
//
// The trade history is read one 7-day window at a time, and the query moves on to the next
// window while a window is empty, up to EndTime (or now): the batch sync stops, or skips ahead,
// when it gets nothing back. Without StartTime, the last 7 days are read. LastTradeID is not
// used; the history cannot be queried by trade id.
func (e *Exchange) QueryTrades(ctx context.Context, symbol string, options *types.TradeQueryOptions) ([]types.Trade, error) {
	if options == nil {
		options = &types.TradeQueryOptions{}
	}

	accountID, err := e.TradingAccountID(ctx)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	var since, until time.Time
	if options.EndTime != nil {
		until = *options.EndTime
	}

	if options.StartTime != nil {
		since = *options.StartTime
	} else {
		end := until
		if end.IsZero() || end.After(now) {
			end = now
		}

		since = end.Add(-historyWindow)
	}

	for _, w := range historyWindows(since, until, now) {
		start, end := w[0], w[1]
		trades, err := paginate(ctx, func(ctx context.Context, cursor string) ([]bullishapi.Trade, bullishapi.Links, error) {
			req := e.client.NewGetTradeHistoryRequest(accountID).
				Symbol(symbol).
				TimeRange(start, end).
				PageSize(bullishapi.PageSize100)
			if cursor != "" {
				req.NextPage(cursor)
			}

			resp, err := req.Do(ctx)
			if err != nil {
				return nil, bullishapi.Links{}, err
			}

			return resp.Data, resp.Links, nil
		})
		if err != nil {
			return nil, err
		}

		if len(trades) == 0 {
			continue
		}

		out, err := e.toGlobalTrades(ctx, trades)
		if err != nil {
			return nil, err
		}

		if options.Limit > 0 && int64(len(out)) > options.Limit {
			out = out[:options.Limit]
		}

		return out, nil
	}

	return nil, nil
}

// QueryClosedOrders returns the filled, cancelled and rejected orders of a symbol created in
// [since, until], oldest first.
//
// Like QueryTrades it reads one 7-day window at a time and moves on while a window has no
// closed orders, because the batch sync skips 30 days ahead on an empty result. lastOrderID is
// not used.
func (e *Exchange) QueryClosedOrders(
	ctx context.Context, symbol string, since, until time.Time, lastOrderID uint64,
) ([]types.Order, error) {
	_ = lastOrderID

	accountID, err := e.TradingAccountID(ctx)
	if err != nil {
		return nil, err
	}

	for _, w := range historyWindows(since, until, time.Now()) {
		start, end := w[0], w[1]
		orders, err := paginate(ctx, func(ctx context.Context, cursor string) ([]bullishapi.Order, bullishapi.Links, error) {
			req := e.client.NewGetOrderHistoryRequest(accountID).
				Symbol(symbol).
				TimeRange(start, end).
				PageSize(bullishapi.PageSize100)
			if cursor != "" {
				req.NextPage(cursor)
			}

			resp, err := req.Do(ctx)
			if err != nil {
				return nil, bullishapi.Links{}, err
			}

			return resp.Data, resp.Links, nil
		})
		if err != nil {
			return nil, err
		}

		var out []types.Order
		for _, o := range orders {
			if o.Status == bullishapi.OrderStatusOpen {
				continue
			}

			out = append(out, toGlobalOrder(o))
		}

		if len(out) == 0 {
			continue
		}

		sort.Slice(out, func(i, j int) bool {
			if out[i].CreationTime.Equal(out[j].CreationTime.Time()) {
				return out[i].OrderID < out[j].OrderID
			}

			return out[i].CreationTime.Before(out[j].CreationTime.Time())
		})

		return out, nil
	}

	return nil, nil
}
