package fubon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/c9s/bbgo/pkg/exchange/fubon/fubonapi"
	"github.com/c9s/bbgo/pkg/types"
)

// interface implementations, checked at compile time
var (
	_ types.Exchange               = (*Exchange)(nil)
	_ types.FuturesExchange        = (*Exchange)(nil)
	_ types.CustomIntervalProvider = (*Exchange)(nil)
)

const (
	// klineWindow is the range of one candle query.
	klineWindow = 30 * 24 * time.Hour

	// defaultKLineLimit applies to a query without a start time and without a limit.
	defaultKLineLimit = 1000

	// tradingMinutesPerDay is the length of both sessions: 08:45-13:45 and 15:00-05:00.
	tradingMinutesPerDay = 1140

	// nightTradingDateLag is how many days after its real date the trading date of a night candle
	// can be. The longest closing, around the Lunar New Year, is about 11 days.
	nightTradingDateLag = 15
)

var errReadOnly = errors.New("not supported yet, the exchange is read-only")

var taipei = time.FixedZone("Asia/Taipei", 8*3600)

// roots are the supported products; the symbol of each is root + "TWD".
var roots = []string{"TXF", "MXF", "TMF"}

// Exchange is the read-only Fubon futures exchange: markets, klines and tickers of the Taiwan index
// futures, each as the continuous near month. Quantities are lots x multiplier; the conversion
// happens only in this package. It is always in futures mode.
type Exchange struct {
	types.FuturesSettings

	client *fubonapi.RestClient
	now    func() time.Time

	mu      sync.Mutex
	markets types.MarketMap // the last product list, guarded by mu
}

// New returns the exchange. sidecarSocket is the unix socket of the sidecar that supplies the market
// data token; without it, FUBON_SIDECAR_SOCKET is used. New does no I/O and does not fail when
// neither is set: a backtest on synced klines creates the exchange without asking it anything.
func New(sidecarSocket string) *Exchange {
	if sidecarSocket == "" {
		sidecarSocket = os.Getenv("FUBON_SIDECAR_SOCKET")
	}
	e := &Exchange{client: fubonapi.NewClient(newTokenFunc(sidecarSocket)), now: time.Now}
	e.UseFutures()
	return e
}

func (e *Exchange) Name() types.ExchangeName    { return types.ExchangeFubon }
func (e *Exchange) PlatformFeeCurrency() string { return "TWD" }

// SupportedInterval returns a new map on each call: the backtest sync deletes from it.
func (e *Exchange) SupportedInterval() map[types.Interval]int {
	return map[types.Interval]int{
		types.Interval1m:  60,
		types.Interval5m:  5 * 60,
		types.Interval15m: 15 * 60,
		types.Interval30m: 30 * 60,
		types.Interval1h:  60 * 60,
	}
}

func (e *Exchange) IsSupportedInterval(interval types.Interval) bool {
	_, ok := e.SupportedInterval()[interval]
	return ok
}

// QueryMarkets reads the multipliers from the product list on every call.
func (e *Exchange) QueryMarkets(ctx context.Context) (types.MarketMap, error) {
	resp, err := e.client.NewGetProductsRequest().ProductType("FUTURE").Session(fubonapi.SessionRegular).Exchange("TAIFEX").Do(ctx)
	if err != nil {
		return nil, err
	}
	products := make(map[string]fubonapi.Product, len(resp.Data))
	for _, p := range resp.Data {
		products[p.Symbol] = p
	}
	markets := make(types.MarketMap, len(roots))
	for _, root := range roots {
		p, ok := products[root]
		if !ok || p.ContractSize.Sign() <= 0 {
			return nil, fmt.Errorf("fubon: missing or invalid contractSize for %s", root)
		}
		markets[root+"TWD"] = toMarket(root, p.ContractSize)
	}
	e.mu.Lock()
	e.markets = maps.Clone(markets) // the caller owns the returned map
	e.mu.Unlock()
	return markets, nil
}

// market returns the market of a symbol and loads the product list on first use: a backtest takes
// the markets from bbgo's file cache, so QueryMarkets may not have been called on this exchange.
func (e *Exchange) market(ctx context.Context, symbol string) (types.Market, error) {
	if !slices.Contains(roots, strings.TrimSuffix(symbol, "TWD")) || !strings.HasSuffix(symbol, "TWD") {
		return types.Market{}, fmt.Errorf("fubon: unknown symbol %s", symbol)
	}
	e.mu.Lock()
	market, loaded := e.markets[symbol]
	e.mu.Unlock()
	if loaded {
		return market, nil
	}
	markets, err := e.QueryMarkets(ctx)
	if err != nil {
		return types.Market{}, err
	}
	return markets[symbol], nil
}

// QueryKLines returns the klines of both sessions, ascending by start time.
//
// Without a limit, a query with a start time returns the first window that has klines. The batch
// query pages like that and takes an empty page for the end, so the windows inside a closed period
// are stepped over here. Without a start time, the last klines before the end time are returned.
func (e *Exchange) QueryKLines(ctx context.Context, symbol string, interval types.Interval, options types.KLineQueryOptions) ([]types.KLine, error) {
	if !e.IsSupportedInterval(interval) {
		return nil, fmt.Errorf("fubon: unsupported interval %s", interval)
	}
	market, err := e.market(ctx, symbol)
	if err != nil {
		return nil, err
	}
	now := e.now()
	end := now
	if options.EndTime != nil && options.EndTime.Before(end) {
		end = *options.EndTime
	}
	limit := options.Limit
	var start time.Time
	if options.StartTime != nil {
		start = *options.StartTime
	} else {
		if limit <= 0 {
			limit = defaultKLineLimit
		}
		// trading days to calendar days, plus room for a long holiday
		tradingDays := limit*interval.Minutes()/tradingMinutesPerDay + 1
		start = end.AddDate(0, 0, -(tradingDays*7/5 + 15))
	}
	var result []types.KLine
	for s := start; !s.After(end); s = s.Add(klineWindow) {
		windowEnd := s.Add(klineWindow)
		last := !windowEnd.Before(end)
		if last {
			windowEnd = end
		}
		page, err := e.queryWindow(ctx, market, interval, s, windowEnd, last, now)
		if err != nil {
			return nil, err
		}
		result = append(result, page...)
		if options.StartTime != nil {
			if limit > 0 && len(result) >= limit {
				return result[:limit], nil
			}
			// The batch query continues from its last kline. A page with only that kline would end
			// it, so go on to the next window then.
			onlyStart := len(result) == 1 && result[0].StartTime.Equal(start)
			if limit <= 0 && len(result) > 0 && !onlyStart {
				return result, nil
			}
		}
		if last {
			break
		}
	}
	if options.StartTime == nil && len(result) > limit {
		result = result[len(result)-limit:]
	}
	return result, nil
}

// queryWindow returns the klines that start within [start, end), or [start, end] if inclusive. The api
// takes trading dates and one session per request, so the klines are filtered by their real start.
func (e *Exchange) queryWindow(ctx context.Context, market types.Market, interval types.Interval, start, end time.Time, inclusive bool, now time.Time) ([]types.KLine, error) {
	localStart, localEnd := start.In(taipei), end.In(taipei)
	from, to := localStart.Format(types.DateFormat), localEnd.Format(types.DateFormat)
	var result []types.KLine
	for _, session := range []fubonapi.Session{fubonapi.SessionRegular, fubonapi.SessionAfterHours} {
		if !sessionCanStart(session, start, end, inclusive) {
			continue
		}
		lastDate := to
		if session == fubonapi.SessionAfterHours {
			lastDate = localEnd.AddDate(0, 0, nightTradingDateLag).Format(types.DateFormat)
		}
		resp, err := e.client.NewGetHistoricalCandlesRequest(market.LocalSymbol).
			Timeframe(fubonapi.Timeframe(strconv.Itoa(interval.Minutes()))).
			From(from).To(lastDate).
			Session(session).
			Sort("asc").
			Do(ctx)
		if fubonapi.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, candle := range resp.Data {
			if candle.Date.Before(start) || candle.Date.After(end) || (!inclusive && candle.Date.Equal(end)) {
				continue
			}
			result = append(result, toKLine(market.Symbol, interval, candle, market.ContractValue, now))
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].StartTime.Before(result[j].StartTime.Time()) })
	return result, nil
}

// sessionCanStart reports whether a candle of the session can start in the window. A re-sync asks for
// every closed period between two sessions, so this saves a request each. 13:45 and 05:00 count as
// possible starts: some days have an extra candle there.
func sessionCanStart(session fubonapi.Session, start, end time.Time, inclusive bool) bool {
	first := start.In(taipei)
	day := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, taipei).AddDate(0, 0, -1)
	for !day.After(end.In(taipei)) {
		var a, b time.Time
		if session == fubonapi.SessionRegular {
			a, b = day.Add(8*time.Hour+45*time.Minute), day.Add(13*time.Hour+45*time.Minute)
		} else {
			a, b = day.Add(15*time.Hour), day.Add(29*time.Hour)
		}
		if !b.Before(start) && (a.Before(end) || inclusive && a.Equal(end)) {
			return true
		}
		day = day.AddDate(0, 0, 1)
	}
	return false
}

// QueryTicker returns the quote of the session that traded last. Buy and Sell are the best bid and ask
// at the last trade, and Volume is the volume of that session.
func (e *Exchange) QueryTicker(ctx context.Context, symbol string) (*types.Ticker, error) {
	market, err := e.market(ctx, symbol)
	if err != nil {
		return nil, err
	}
	var latest *fubonapi.Quote
	for _, night := range []bool{false, true} {
		req := e.client.NewGetQuoteRequest(market.LocalSymbol + "1!")
		if night {
			req.Session("afterhours")
		}
		quote, err := req.Do(ctx)
		if fubonapi.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if quote.LastTrade != nil && (latest == nil || quote.LastTrade.Time.Time().After(latest.LastTrade.Time.Time())) {
			latest = quote
		}
	}
	if latest == nil {
		return nil, fmt.Errorf("fubon: no last trade for %s", symbol)
	}
	return toTicker(latest, market.ContractValue), nil
}

// QueryTickers returns the tickers of the given symbols, or of all markets without one.
func (e *Exchange) QueryTickers(ctx context.Context, symbols ...string) (map[string]types.Ticker, error) {
	if len(symbols) == 0 {
		for _, root := range roots {
			symbols = append(symbols, root+"TWD")
		}
	}
	result := make(map[string]types.Ticker, len(symbols))
	for _, symbol := range symbols {
		ticker, err := e.QueryTicker(ctx, symbol)
		if err != nil {
			return nil, err
		}
		result[symbol] = *ticker
	}
	return result, nil
}

func unsupported(method string) error {
	return fmt.Errorf("fubon: %s: %w", method, errReadOnly)
}

func (e *Exchange) QueryAccount(context.Context) (*types.Account, error) {
	return nil, unsupported("QueryAccount")
}

func (e *Exchange) QueryAccountBalances(context.Context) (types.BalanceMap, error) {
	return nil, unsupported("QueryAccountBalances")
}

func (e *Exchange) SubmitOrder(context.Context, types.SubmitOrder) (*types.Order, error) {
	return nil, unsupported("SubmitOrder")
}

func (e *Exchange) QueryOpenOrders(context.Context, string) ([]types.Order, error) {
	return nil, unsupported("QueryOpenOrders")
}

func (e *Exchange) CancelOrders(context.Context, ...types.Order) error {
	return unsupported("CancelOrders")
}

func (e *Exchange) CancelReplace(context.Context, types.CancelReplaceModeType, types.Order) (*types.Order, error) {
	return nil, unsupported("CancelReplace")
}

// Stream is a placeholder: market data streaming is not supported yet.
type Stream struct {
	types.StandardStream
}

// Connect always fails.
func (s *Stream) Connect(context.Context) error {
	return unsupported("Stream.Connect")
}

func (e *Exchange) NewStream() types.Stream {
	return &Stream{StandardStream: types.NewStandardStream()}
}
