package bullish

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"

	"github.com/c9s/bbgo/pkg/core/klinedriver"
	"github.com/c9s/bbgo/pkg/exchange/bullish/bullishapi"
	"github.com/c9s/bbgo/pkg/types"
)

// The WebSocket topics.
const (
	topicL2Orderbook     = "l2Orderbook"
	topicL1Orderbook     = "l1Orderbook"
	topicAnonymousTrades = "anonymousTrades"
	topicOrders          = "orders"
	topicTrades          = "trades"
	topicAssetAccounts   = "assetAccounts"
)

// The parameters of a subscription.
const (
	paramTopic            = "topic"
	paramSymbol           = "symbol"
	paramTradingAccountID = "tradingAccountId"
)

// klineTick is how often the kline drivers close and emit the klines they build from trades.
const klineTick = time.Second

var bookGapLogLimiter = rate.NewLimiter(rate.Every(time.Minute), 1)

var (
	_ types.Stream             = (*Stream)(nil)
	_ types.StreamLoggerSetter = (*Stream)(nil)
)

// Stream is the Bullish WebSocket stream.
//
// Bullish serves each kind of data on its own WebSocket. A public stream connects to the order
// book WebSocket for the book and book ticker subscriptions, and opens a second connection to
// the trades WebSocket for market trades and klines; with no book subscription the trades
// WebSocket is its only connection. Bullish has no candle channel: klines are built from the
// market trades. A private stream connects to the private data WebSocket, authenticated by the
// session JWT in a cookie.
//
//go:generate callbackgen -type Stream
type Stream struct {
	types.StandardStream

	exchange *Exchange

	// tradesStream is the second connection of a public stream that subscribes to both the
	// order book and trades.
	tradesStream *types.StandardStream

	klineDrivers []*klinedriver.TickKLineDriver

	logger logrus.FieldLogger

	commandID atomic.Uint64

	stateMu sync.Mutex
	// lastBookSequence is the end of the sequence range of the last l2Orderbook message, per
	// symbol, to detect a lost message.
	lastBookSequence map[string]int64
	// lastTradeID is the id of the last market trade emitted, per symbol, to skip the trades
	// a snapshot repeats.
	lastTradeID map[string]uint64

	l2BookEventCallbacks        []func(e L2BookEvent)
	l1BookEventCallbacks        []func(e L1BookEvent)
	marketTradesEventCallbacks  []func(e MarketTradesEvent)
	ordersEventCallbacks        []func(e OrdersEvent)
	tradesEventCallbacks        []func(e TradesEvent)
	assetAccountsEventCallbacks []func(e AssetAccountsEvent)
}

func NewStream(ex *Exchange) *Stream {
	s := &Stream{
		StandardStream:   types.NewStandardStream(),
		exchange:         ex,
		lastBookSequence: map[string]int64{},
		lastTradeID:      map[string]uint64{},
	}

	s.SetLogger(log)
	s.SetParser(parseWebSocketEvent)
	s.SetDispatcher(s.dispatchEvent)
	s.SetEndpointCreator(s.createEndpoint)
	s.SetHeaderCreator(s.createHeader)
	s.SetHeartBeat(keepalive)

	s.OnL2BookEvent(s.handleL2BookEvent)
	s.OnL1BookEvent(s.handleL1BookEvent)
	s.OnMarketTradesEvent(s.handleMarketTradesEvent)
	s.OnOrdersEvent(s.handleOrdersEvent)
	s.OnTradesEvent(s.handleTradesEvent)
	s.OnAssetAccountsEvent(s.handleAssetAccountsEvent)

	s.SetBeforeConnect(s.beforeConnect)
	s.OnConnect(s.handleConnect)
	s.OnDisconnect(s.handleDisconnect)
	return s
}

// SetLogger sets the logger of the stream and of its trades connection.
func (s *Stream) SetLogger(logger logrus.FieldLogger) {
	s.logger = logger
	s.StandardStream.SetLogger(logger)
	if s.tradesStream != nil {
		s.tradesStream.SetLogger(logger.WithField("endpoint", "trades"))
	}
}

// publicPlan splits the public subscriptions over the two WebSockets: the order book topics,
// and the symbols whose trades are needed, for market trades or klines.
type publicPlan struct {
	book         []map[string]string
	tradeSymbols []string
	klines       map[string][]types.Interval
	unsupported  []types.Subscription
}

func newPublicPlan(subs []types.Subscription) publicPlan {
	plan := publicPlan{klines: map[string][]types.Interval{}}
	seenBook := map[string]bool{}
	seenTrades := map[string]bool{}

	addBook := func(topic, symbol string) {
		if key := topic + symbol; !seenBook[key] {
			seenBook[key] = true
			plan.book = append(plan.book, map[string]string{paramTopic: topic, paramSymbol: symbol})
		}
	}

	addTrades := func(symbol string) {
		if !seenTrades[symbol] {
			seenTrades[symbol] = true
			plan.tradeSymbols = append(plan.tradeSymbols, symbol)
		}
	}

	for _, sub := range subs {
		switch sub.Channel {
		case types.BookChannel:
			addBook(topicL2Orderbook, sub.Symbol)
		case types.BookTickerChannel:
			addBook(topicL1Orderbook, sub.Symbol)
		case types.MarketTradeChannel:
			addTrades(sub.Symbol)
		case types.KLineChannel:
			addTrades(sub.Symbol)
			plan.klines[sub.Symbol] = append(plan.klines[sub.Symbol], sub.Options.Interval)
		default:
			plan.unsupported = append(plan.unsupported, sub)
		}
	}

	return plan
}

// Connect connects the stream, and the trades connection of a public stream that needs one.
func (s *Stream) Connect(ctx context.Context) error {
	if s.PublicOnly {
		s.setupPublic()
	}

	if err := s.StandardStream.Connect(ctx); err != nil {
		return err
	}

	if s.tradesStream != nil {
		if err := s.tradesStream.Connect(ctx); err != nil {
			return err
		}
	}

	// the drivers keep running across reconnects; trades just pause while disconnected
	for _, driver := range s.klineDrivers {
		driver.Run(ctx)
	}

	return nil
}

func (s *Stream) Close() error {
	if s.tradesStream != nil {
		_ = s.tradesStream.Close()
	}

	return s.StandardStream.Close()
}

// setupPublic creates the kline drivers and, when the stream needs both WebSockets, the
// trades connection.
func (s *Stream) setupPublic() {
	plan := newPublicPlan(s.GetSubscriptions())
	for _, sub := range plan.unsupported {
		s.logger.Warnf("bullish: the %s channel is not supported, %s skipped", sub.Channel, sub.Symbol)
	}

	s.klineDrivers = nil
	for symbol, intervals := range plan.klines {
		driver := klinedriver.NewTickKLineDriver(symbol, klineTick)
		for _, interval := range intervals {
			if err := driver.AddInterval(interval); err != nil {
				log.WithError(err).Warnf("bullish: unable to build %s %s klines", symbol, interval)
			}
		}

		driver.SetKLineEmitter(s)
		symbol := symbol
		s.OnMarketTrade(func(trade types.Trade) {
			if trade.Symbol == symbol {
				driver.AddTrade(trade)
			}
		})
		s.klineDrivers = append(s.klineDrivers, driver)
	}

	if len(plan.book) == 0 || len(plan.tradeSymbols) == 0 || s.tradesStream != nil {
		return
	}

	trades := types.NewStandardStream()
	trades.SetPublicOnly()
	trades.SetParser(parseWebSocketEvent)
	trades.SetDispatcher(s.dispatchEvent)
	trades.SetHeartBeat(keepalive)
	trades.SetEndpointCreator(func(ctx context.Context) (string, error) {
		return s.exchange.wsBaseURL + bullishapi.WebSocketTradesPath, nil
	})
	trades.OnConnect(func() {
		plan := newPublicPlan(s.GetSubscriptions())
		s.subscribe(trades.Conn, tradeSubscriptions(plan.tradeSymbols))
	})

	s.tradesStream = &trades
	s.SetLogger(s.logger)
}

func tradeSubscriptions(symbols []string) []map[string]string {
	out := make([]map[string]string, 0, len(symbols))
	for _, symbol := range symbols {
		out = append(out, map[string]string{paramTopic: topicAnonymousTrades, paramSymbol: symbol})
	}

	return out
}

func (s *Stream) createEndpoint(ctx context.Context) (string, error) {
	base := s.exchange.wsBaseURL
	if !s.PublicOnly {
		accountID, err := s.exchange.TradingAccountID(ctx)
		if err != nil {
			return "", err
		}

		return base + bullishapi.WebSocketPrivateDataPath + "?tradingAccountId=" + url.QueryEscape(accountID), nil
	}

	if len(newPublicPlan(s.GetSubscriptions()).book) > 0 {
		return base + bullishapi.WebSocketOrderBookPath, nil
	}

	return base + bullishapi.WebSocketTradesPath, nil
}

// createHeader authenticates the private WebSocket with the session JWT, as the JWT_COOKIE
// cookie. It runs on every dial, and the client renews the session before it expires.
func (s *Stream) createHeader(ctx context.Context) (http.Header, error) {
	if s.PublicOnly {
		return nil, nil
	}

	session, err := s.exchange.client.Session(ctx)
	if err != nil {
		return nil, err
	}

	header := http.Header{}
	header.Set("Cookie", "JWT_COOKIE="+session.Token)
	return header, nil
}

// beforeConnect loads what the private stream needs before connecting: the trading account,
// and the markets, which the trade conversion needs for the fee currency.
func (s *Stream) beforeConnect(ctx context.Context) error {
	if s.PublicOnly {
		return nil
	}

	if _, err := s.exchange.TradingAccountID(ctx); err != nil {
		return err
	}

	if _, err := s.exchange.QueryMarkets(ctx); err != nil {
		log.WithError(err).Warn("bullish: unable to load the markets, trade fee currencies will be missing")
	}

	return nil
}

func (s *Stream) handleConnect() {
	if !s.PublicOnly {
		accountID, err := s.exchange.TradingAccountID(context.Background())
		if err != nil {
			log.WithError(err).Error("bullish: no trading account to subscribe to")
			return
		}

		// trades before orders, so that a fill arrives before the order update it causes
		var subs []map[string]string
		for _, topic := range []string{topicTrades, topicOrders, topicAssetAccounts} {
			subs = append(subs, map[string]string{paramTopic: topic, paramTradingAccountID: accountID})
		}

		s.subscribe(s.Conn, subs)

		// the handshake is authenticated by the JWT; an invalid one is refused before this
		go s.EmitAuth()
		return
	}

	plan := newPublicPlan(s.GetSubscriptions())
	if len(plan.book) > 0 {
		s.subscribe(s.Conn, plan.book)
		return
	}

	s.subscribe(s.Conn, tradeSubscriptions(plan.tradeSymbols))
}

func (s *Stream) handleDisconnect() {
	s.stateMu.Lock()
	s.lastBookSequence = map[string]int64{}
	s.stateMu.Unlock()
}

func (s *Stream) subscribe(conn *websocket.Conn, subs []map[string]string) {
	if conn == nil {
		return
	}

	for _, params := range subs {
		req := rpcRequest{
			JSONRPC: "2.0",
			Type:    "command",
			Method:  "subscribe",
			Params:  params,
			ID:      strconv.FormatUint(s.nextCommandID(), 10),
		}

		if err := conn.WriteJSON(req); err != nil {
			log.WithError(err).Errorf("bullish: unable to subscribe to %v", params)
		}
	}
}

func (s *Stream) nextCommandID() uint64 {
	return uint64(time.Now().UnixMilli())*1000 + s.commandID.Add(1)%1000
}

// keepalive sends the keepalivePing command: Bullish closes a WebSocket idle for 5 minutes,
// and the pong it replies with keeps the read deadline from expiring on a quiet private stream.
func keepalive(conn *websocket.Conn) error {
	return conn.WriteJSON(rpcRequest{
		JSONRPC: "2.0",
		Type:    "command",
		Method:  "keepalivePing",
		Params:  map[string]string{},
		ID:      strconv.FormatInt(time.Now().UnixMilli(), 10),
	})
}

func (s *Stream) dispatchEvent(e interface{}) {
	switch et := e.(type) {
	case *rpcResponse:
		if et.Error != nil {
			log.Errorf("bullish: websocket command %s failed: %s", et.ID, et.Error)
		} else if et.Result != nil {
			log.Debugf("bullish: websocket command %s: %s", et.ID, et.Result.Message)
		}

	case *ErrorEvent:
		log.Errorf("bullish: websocket error %s %s %s", et.ErrorCode, et.ErrorCodeName, et.Message)

	case *L2BookEvent:
		s.EmitL2BookEvent(*et)

	case *L1BookEvent:
		s.EmitL1BookEvent(*et)

	case *MarketTradesEvent:
		s.EmitMarketTradesEvent(*et)

	case *OrdersEvent:
		s.EmitOrdersEvent(*et)

	case *TradesEvent:
		s.EmitTradesEvent(*et)

	case *AssetAccountsEvent:
		s.EmitAssetAccountsEvent(*et)
	}
}

// handleL2BookEvent emits the book. Every message is a full snapshot, so a lost message only
// delays the book; it is still logged, from a gap in the sequence ranges.
func (s *Stream) handleL2BookEvent(e L2BookEvent) {
	if len(e.SequenceNumberRange) == 2 {
		s.stateMu.Lock()
		last, ok := s.lastBookSequence[e.Symbol]
		s.lastBookSequence[e.Symbol] = e.SequenceNumberRange[1]
		s.stateMu.Unlock()

		if ok && e.SequenceNumberRange[0] != last+1 && bookGapLogLimiter.Allow() {
			log.Warnf("bullish: %s order book sequence gap: %d after %d", e.Symbol, e.SequenceNumberRange[0], last)
		}
	}

	s.EmitBookSnapshot(e.toGlobalOrderBook())
}

func (s *Stream) handleL1BookEvent(e L1BookEvent) {
	s.EmitBookTickerUpdate(e.toGlobalBookTicker())
}

// handleMarketTradesEvent emits the new trades, oldest first. The snapshot sent on subscription
// repeats the latest 100 trades: on the first connection they are only remembered, after a
// reconnect the ones not seen yet are emitted.
func (s *Stream) handleMarketTradesEvent(e MarketTradesEvent) {
	trades := make([]types.Trade, 0, len(e.Trades))
	for _, t := range e.Trades {
		trades = append(trades, toGlobalMarketTrade(t))
	}

	sort.Slice(trades, func(i, j int) bool { return trades[i].ID < trades[j].ID })

	s.stateMu.Lock()
	last, seen := s.lastTradeID[e.Symbol]
	var out []types.Trade
	for _, t := range trades {
		if t.ID != 0 && t.ID <= last {
			continue
		}

		out = append(out, t)
		if t.ID > last {
			last = t.ID
		}
	}

	s.lastTradeID[e.Symbol] = last
	s.stateMu.Unlock()

	if e.Snapshot && !seen {
		return
	}

	for _, t := range out {
		s.EmitMarketTrade(t)
	}
}

// handleOrdersEvent emits order updates. The snapshot sent on subscription lists the recent
// orders, closed ones included (verified); only its open orders are emitted, to seed the order
// state, as the closed ones are history and not updates.
func (s *Stream) handleOrdersEvent(e OrdersEvent) {
	for _, o := range e.Orders {
		if e.Snapshot && o.Status != bullishapi.OrderStatusOpen {
			continue
		}

		s.EmitOrderUpdate(toGlobalOrder(o))
	}
}

// handleTradesEvent emits the trades of the account. The snapshot sent on subscription replays
// recent trades (verified), which are not new fills and are not emitted: emitting them would
// feed old fills to the strategies on every connect. The trade history is synced over REST.
func (s *Stream) handleTradesEvent(e TradesEvent) {
	if e.Snapshot {
		return
	}

	for _, t := range e.Trades {
		market, ok := s.exchange.cachedMarket(t.Symbol)
		if !ok {
			log.Warnf("bullish: no market for %s, the fee currency of trade %s is unknown", t.Symbol, t.TradeID)
		}

		s.EmitTradeUpdate(toGlobalTrade(t, market))
	}
}

func (s *Stream) handleAssetAccountsEvent(e AssetAccountsEvent) {
	balances := toGlobalBalances(e.Accounts)
	if e.Snapshot {
		s.EmitBalanceSnapshot(balances)
		return
	}

	s.EmitBalanceUpdate(balances)
}

func (s *Stream) String() string {
	if s.PublicOnly {
		return fmt.Sprintf("bullish public stream %v", s.GetSubscriptions())
	}

	return "bullish user data stream"
}
