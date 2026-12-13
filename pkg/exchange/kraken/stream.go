package kraken

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/time/rate"

	"github.com/c9s/bbgo/pkg/exchange/kraken/krakenapi"
	"github.com/c9s/bbgo/pkg/exchange/retry"
	"github.com/c9s/bbgo/pkg/types"
)

const (
	// pingInterval is how often the application level ping is sent. Kraken closes connections
	// that stay silent for about a minute.
	pingInterval = 30 * time.Second

	// writeTimeout bounds every frame the stream writes.
	writeTimeout = 10 * time.Second

	// defaultBookDepth is the book depth when the subscription does not ask for one.
	defaultBookDepth = 100

	// candleCloseGrace is how long after its interval end an open candle is closed when no
	// update of the next interval has arrived. It absorbs the clock difference with the
	// server, whose interval_begin the candles are timed by.
	candleCloseGrace = 2 * time.Second

	// balanceRefreshDelay coalesces the balance updates of one trade (one per asset) into
	// one REST query.
	balanceRefreshDelay = 500 * time.Millisecond
)

// streamLogLimiter keeps a malformed feed from flooding the log.
var streamLogLimiter = rate.NewLimiter(rate.Every(time.Minute), 1)

// interface implementations, checked at compile time
var _ types.Stream = (*Stream)(nil)

// Stream is the Spot WebSocket v2 stream.
//
// The public stream connects to ws.kraken.com/v2, the private one to ws-auth.kraken.com/v2.
// The private channels are authenticated with a token minted over REST for every connection:
// a token is only valid for subscribing within 15 minutes of its creation, while an
// established subscription does not expire.
//
//go:generate callbackgen -type Stream -interface
type Stream struct {
	types.StandardStream

	exchange *Exchange
	client   *krakenapi.RestClient

	// writeMu serializes the frames written by the stream: the subscriptions, written from
	// the connect handler and from the token goroutine, and the heartbeat pings.
	writeMu sync.Mutex

	// stateMu guards the per-connection state below, reset on disconnect.
	stateMu sync.Mutex

	// books is the local order book of each symbol, needed to truncate the book to the
	// subscribed depth: Kraken does not send removals for the levels pushed out of it.
	books map[string]*localBook

	// bookDepths is the subscribed book depth of each display symbol.
	bookDepths map[string]int

	// candles is the open candle of each symbol and interval.
	candles map[candleKey]*candleState

	// orders is the merged state of each order seen on the executions channel, by order id.
	orders map[string]*orderState

	balanceRefreshC chan struct{}

	// lastCandleCheck is when closeDueCandles last ran; only the dispatcher touches it.
	lastCandleCheck time.Time

	bookEventCallbacks       []func(e *krakenapi.BookEvent)
	tickerEventCallbacks     []func(e *krakenapi.TickerEvent)
	tradeEventCallbacks      []func(e *krakenapi.TradeEvent)
	ohlcEventCallbacks       []func(e *krakenapi.OHLCEvent)
	executionsEventCallbacks []func(e *krakenapi.ExecutionsEvent)
	balancesEventCallbacks   []func(e *krakenapi.BalancesEvent)
	responseCallbacks        []func(e *krakenapi.WebSocketResponse)
}

type localBook struct {
	depth int
	book  types.SliceOrderBook
}

type candleKey struct {
	symbol   string
	interval types.Interval
}

type candleState struct {
	data krakenapi.OHLCData

	// closedBefore is the start time of the next candle once the open one has been emitted
	// as closed; a late update of an older candle is dropped.
	closedBefore time.Time
	closed       bool
}

type orderState struct {
	report    krakenapi.ExecutionReport
	createdAt time.Time
}

func NewStream(ex *Exchange, client *krakenapi.RestClient) *Stream {
	s := &Stream{
		StandardStream:  types.NewStandardStream(),
		exchange:        ex,
		client:          client,
		balanceRefreshC: make(chan struct{}, 1),
	}
	s.resetState()

	s.SetLogger(log)
	s.SetParser(parseWebSocketMessage)
	s.SetDispatcher(s.dispatchEvent)
	s.SetEndpointCreator(s.createEndpoint)
	s.SetPingInterval(pingInterval)
	s.SetHeartBeat(s.ping)
	s.SetBeforeConnect(s.beforeConnect)

	s.OnBookEvent(s.handleBookEvent)
	s.OnTickerEvent(s.handleTickerEvent)
	s.OnTradeEvent(s.handleTradeEvent)
	s.OnOhlcEvent(s.handleOHLCEvent)
	s.OnExecutionsEvent(s.handleExecutionsEvent)
	s.OnBalancesEvent(s.handleBalancesEvent)
	s.OnResponse(s.handleResponse)

	s.OnConnect(s.handleConnect)
	s.OnDisconnect(s.resetState)
	s.OnAuth(func() {
		go s.emitBalanceSnapshot()
	})

	return s
}

// parseWebSocketMessage maps the pong and heartbeat frames to types.WebsocketPongEvent, so that
// they are not emitted as raw messages: a heartbeat arrives every second.
func parseWebSocketMessage(message []byte) (interface{}, error) {
	e, err := krakenapi.ParseWebSocketMessage(message)
	if err != nil {
		return nil, err
	}

	switch e.(type) {
	case *krakenapi.PongEvent, *krakenapi.HeartbeatEvent:
		return &types.WebsocketPongEvent{}, nil
	}

	return e, nil
}

func (s *Stream) createEndpoint(ctx context.Context) (string, error) {
	if s.PublicOnly {
		return krakenapi.PublicWebSocketURL, nil
	}

	return krakenapi.PrivateWebSocketURL, nil
}

// beforeConnect loads the symbol registry, which every handler converts the symbols with.
func (s *Stream) beforeConnect(ctx context.Context) error {
	return s.exchange.ensureSymbols(ctx)
}

func (s *Stream) resetState() {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	s.books = map[string]*localBook{}
	s.bookDepths = map[string]int{}
	s.candles = map[candleKey]*candleState{}
	s.orders = map[string]*orderState{}
}

func (s *Stream) dispatchEvent(e interface{}) {
	// Kraken sends heartbeats only on an idle connection, so the candles whose interval is
	// over are checked on any message, at most once per second.
	if now := time.Now(); now.Sub(s.lastCandleCheck) >= time.Second {
		s.lastCandleCheck = now
		s.closeDueCandles(now)
	}

	switch et := e.(type) {
	case *krakenapi.WebSocketResponse:
		s.EmitResponse(et)
	case *krakenapi.BookEvent:
		s.EmitBookEvent(et)
	case *krakenapi.TickerEvent:
		s.EmitTickerEvent(et)
	case *krakenapi.TradeEvent:
		s.EmitTradeEvent(et)
	case *krakenapi.OHLCEvent:
		s.EmitOhlcEvent(et)
	case *krakenapi.ExecutionsEvent:
		s.EmitExecutionsEvent(et)
	case *krakenapi.BalancesEvent:
		s.EmitBalancesEvent(et)
	case *types.WebsocketPongEvent:
	case *krakenapi.StatusEvent:
		for _, d := range et.Data {
			log.Infof("kraken websocket status: system %s, api %s", d.System, d.APIVersion)
		}
	case nil:
	default:
		log.Debugf("skip dispatching kraken websocket message of type %T", e)
	}
}

// writeJSON writes a frame to the given connection. It takes the connection rather than
// reading s.Conn, so that a goroutine never writes to a connection that has been replaced.
func (s *Stream) writeJSON(conn *websocket.Conn, v interface{}) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if err := conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return err
	}

	return conn.WriteJSON(v)
}

func (s *Stream) ping(conn *websocket.Conn) error {
	return s.writeJSON(conn, krakenapi.WebSocketRequest{Method: krakenapi.MethodPing})
}

func (s *Stream) handleConnect() {
	conn, ctx := s.Conn, s.ConnCtx

	if !s.PublicOnly {
		go s.subscribePrivateChannels(ctx, conn)
		go s.balanceRefresher(ctx)
		return
	}

	requests, depths := s.buildPublicSubscriptions(s.GetSubscriptions())

	s.stateMu.Lock()
	s.bookDepths = depths
	s.stateMu.Unlock()

	for _, req := range requests {
		if err := s.writeJSON(conn, req); err != nil {
			log.WithError(err).Errorf("unable to send the subscription %s", req)
		}
	}
}

// bookDepth returns the smallest Kraken book depth that covers the requested depth.
func bookDepth(depth types.Depth) int {
	switch depth {
	case types.DepthLevel1, types.DepthLevel5:
		return 10
	case types.DepthLevel15, types.DepthLevel20:
		return 25
	case types.DepthLevel50, types.DepthLevelMedium:
		return 100
	case types.DepthLevel200:
		return 500
	case types.DepthLevelFull:
		return 1000
	}

	return defaultBookDepth
}

// buildPublicSubscriptions converts the subscriptions into subscribe requests, one per channel
// and depth or interval, each listing its symbols. It also returns the book depth of each
// display symbol.
func (s *Stream) buildPublicSubscriptions(subs []types.Subscription) ([]krakenapi.WebSocketRequest, map[string]int) {
	type key struct {
		channel  string
		depth    int
		interval int
	}

	symbols := map[key][]string{}
	depths := map[string]int{}

	for _, sub := range subs {
		names, err := s.exchange.symbols.lookup(sub.Symbol)
		if err != nil {
			log.WithError(err).Errorf("unable to subscribe %s %s", sub.Channel, sub.Symbol)
			continue
		}

		var k key
		switch sub.Channel {
		case types.BookChannel:
			k = key{channel: krakenapi.ChannelBook, depth: bookDepth(sub.Options.Depth)}
			depths[names.Display] = k.depth

		case types.BookTickerChannel:
			k = key{channel: krakenapi.ChannelTicker}

		case types.MarketTradeChannel:
			k = key{channel: krakenapi.ChannelTrade}

		case types.KLineChannel:
			localInterval, err := toLocalInterval(sub.Options.Interval)
			if err != nil {
				log.WithError(err).Errorf("unable to subscribe %s %s", sub.Channel, sub.Symbol)
				continue
			}

			k = key{channel: krakenapi.ChannelOHLC, interval: int(localInterval)}

		default:
			log.Errorf("kraken: unsupported public channel %s", sub.Channel)
			continue
		}

		symbols[k] = append(symbols[k], names.Display)
	}

	requests := make([]krakenapi.WebSocketRequest, 0, len(symbols))
	for k, syms := range symbols {
		sort.Strings(syms)
		requests = append(requests, krakenapi.WebSocketRequest{
			Method: krakenapi.MethodSubscribe,
			Params: &krakenapi.SubscribeParams{
				Channel:  k.channel,
				Symbol:   syms,
				Depth:    k.depth,
				Interval: k.interval,
			},
		})
	}

	sort.Slice(requests, func(i, j int) bool {
		a, b := requests[i].Params, requests[j].Params
		if a.Channel != b.Channel {
			return a.Channel < b.Channel
		}

		return a.Depth+a.Interval < b.Depth+b.Interval
	})

	return requests, depths
}

// subscribePrivateChannels mints a token and subscribes the executions and balances channels.
// It runs in its own goroutine, so that the REST call does not hold up the connection; the
// executions acknowledgement emits the auth event.
func (s *Stream) subscribePrivateChannels(ctx context.Context, conn *websocket.Conn) {
	var token string
	err := retry.GeneralBackoff(ctx, func() error {
		resp, err := s.client.NewGetWebSocketsTokenRequest().Do(ctx)
		if err != nil {
			return err
		}

		token = resp.Token
		return nil
	})
	if err != nil {
		if ctx.Err() == nil {
			log.WithError(err).Error("unable to get the websocket token, reconnecting")
			s.Reconnect()
		}
		return
	}

	yes, no := true, false
	requests := []krakenapi.WebSocketRequest{
		{
			Method: krakenapi.MethodSubscribe,
			Params: &krakenapi.SubscribeParams{
				Channel: krakenapi.ChannelExecutions,
				Token:   token,
				// the open orders seed the order state; the trades are synced over REST
				SnapOrders: &yes,
				SnapTrades: &no,
			},
		},
		{
			Method: krakenapi.MethodSubscribe,
			Params: &krakenapi.SubscribeParams{
				Channel: krakenapi.ChannelBalances,
				Token:   token,
				// the balance snapshot comes from REST, which also has the amount on hold
				Snapshot: &no,
			},
		},
	}

	for _, req := range requests {
		if ctx.Err() != nil {
			return
		}

		if err := s.writeJSON(conn, req); err != nil {
			log.WithError(err).Errorf("unable to send the subscription %s", req)
			return
		}
	}
}

func (s *Stream) handleResponse(resp *krakenapi.WebSocketResponse) {
	if resp.Method != krakenapi.MethodSubscribe {
		return
	}

	result, err := resp.ParseResult()
	if err != nil {
		log.WithError(err).Errorf("unable to parse the subscription result %s", resp.Result)
		return
	}

	if !resp.Success {
		log.Errorf("kraken subscription to %s %s failed: %s", result.Channel, result.Symbol, resp.Error)

		// a private subscription that fails leaves the stream unauthenticated; a new
		// connection gets a new token
		if result.Channel == krakenapi.ChannelExecutions || result.Channel == krakenapi.ChannelBalances {
			s.Reconnect()
		}
		return
	}

	for _, w := range result.Warnings {
		log.Debugf("kraken subscription to %s warning: %s", result.Channel, w)
	}

	if result.Channel == krakenapi.ChannelExecutions {
		s.EmitAuth()
	}
}

func (s *Stream) emitBalanceSnapshot() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var balances types.BalanceMap
	err := retry.GeneralBackoff(ctx, func() (err error) {
		balances, err = s.exchange.QueryAccountBalances(ctx)
		return err
	})
	if err != nil {
		log.WithError(err).Error("no more attempts to retrieve the balances")
		return
	}

	s.EmitBalanceSnapshot(balances)
}

// balanceRefresher re-reads the balances over REST after balance updates. The balances channel
// reports the total balance only, not the amount held by open orders, so the REST balances
// remain the source of truth. It runs for the lifetime of one connection.
func (s *Stream) balanceRefresher(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.balanceRefreshC:
		}

		// coalesce the updates of one trade, one per asset
		select {
		case <-ctx.Done():
			return
		case <-time.After(balanceRefreshDelay):
		}

		select {
		case <-s.balanceRefreshC:
		default:
		}

		s.emitBalanceSnapshot()
	}
}

func (s *Stream) handleBalancesEvent(e *krakenapi.BalancesEvent) {
	if e.Type != krakenapi.MessageTypeUpdate {
		return
	}

	select {
	case s.balanceRefreshC <- struct{}{}:
	default:
	}
}

func toPriceVolumes(levels []krakenapi.BookLevel) types.PriceVolumeSlice {
	pvs := make(types.PriceVolumeSlice, 0, len(levels))
	for _, l := range levels {
		pvs = append(pvs, types.PriceVolume{Price: l.Price, Volume: l.Qty})
	}

	return pvs
}

// truncate cuts the side to depth levels and returns the levels cut off, as removals.
func truncate(side types.PriceVolumeSlice, depth int) (types.PriceVolumeSlice, types.PriceVolumeSlice) {
	if depth <= 0 || len(side) <= depth {
		return side, nil
	}

	removed := make(types.PriceVolumeSlice, 0, len(side)-depth)
	for _, pv := range side[depth:] {
		removed = append(removed, types.PriceVolume{Price: pv.Price})
	}

	return side[:depth], removed
}

// handleBookEvent keeps a local book per symbol so that it can truncate it to the subscribed
// depth after each update, and emits the levels cut off as removals: Kraken leaves that to the
// client, and a consumer merging the updates would otherwise keep stale levels forever.
//
// The CRC32 checksum is not verified: it is computed over the number text as the server wrote
// it, trailing zeros included, which fixedpoint.Value does not keep.
func (s *Stream) handleBookEvent(e *krakenapi.BookEvent) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	for _, d := range e.Data {
		symbol, err := s.exchange.symbols.toGlobalSymbol(d.Symbol)
		if err != nil {
			if streamLogLimiter.Allow() {
				log.WithError(err).Error("unable to convert the book symbol")
			}
			continue
		}

		depth := s.bookDepths[d.Symbol]
		if depth == 0 {
			depth = defaultBookDepth
		}

		update := types.SliceOrderBook{
			Symbol: symbol,
			Bids:   toPriceVolumes(d.Bids),
			Asks:   toPriceVolumes(d.Asks),
			Time:   d.Timestamp,
		}

		if e.Type == krakenapi.MessageTypeSnapshot {
			lb := &localBook{depth: depth}
			lb.book.Symbol = symbol
			lb.book.Load(update)
			lb.book.Bids, _ = truncate(lb.book.Bids, depth)
			lb.book.Asks, _ = truncate(lb.book.Asks, depth)
			s.books[symbol] = lb

			s.EmitBookSnapshot(types.SliceOrderBook{
				Symbol: symbol,
				Bids:   lb.book.Bids.Copy(),
				Asks:   lb.book.Asks.Copy(),
				Time:   d.Timestamp,
			})
			continue
		}

		lb, ok := s.books[symbol]
		if !ok {
			// an update before the snapshot cannot be applied
			continue
		}

		lb.book.Update(update)

		var removedBids, removedAsks types.PriceVolumeSlice
		lb.book.Bids, removedBids = truncate(lb.book.Bids, lb.depth)
		lb.book.Asks, removedAsks = truncate(lb.book.Asks, lb.depth)

		update.Bids = append(update.Bids, removedBids...)
		update.Asks = append(update.Asks, removedAsks...)
		s.EmitBookUpdate(update)
	}
}

func (s *Stream) handleTickerEvent(e *krakenapi.TickerEvent) {
	for _, d := range e.Data {
		symbol, err := s.exchange.symbols.toGlobalSymbol(d.Symbol)
		if err != nil {
			continue
		}

		s.EmitBookTickerUpdate(types.BookTicker{
			Symbol:   symbol,
			Buy:      d.Bid,
			BuySize:  d.BidQty,
			Sell:     d.Ask,
			SellSize: d.AskQty,
		})
	}
}

func (s *Stream) handleTradeEvent(e *krakenapi.TradeEvent) {
	// the snapshot replays recent trades, which are not new market trades
	if e.Type == krakenapi.MessageTypeSnapshot {
		return
	}

	for _, d := range e.Data {
		symbol, err := s.exchange.symbols.toGlobalSymbol(d.Symbol)
		if err != nil {
			continue
		}

		side := toGlobalSide(d.Side)
		s.EmitMarketTrade(types.Trade{
			ID:            d.TradeID,
			Exchange:      types.ExchangeKraken,
			Price:         d.Price,
			Quantity:      d.Qty,
			QuoteQuantity: d.Price.Mul(d.Qty),
			Symbol:        symbol,
			Side:          side,
			IsBuyer:       side == types.SideTypeBuy,
			Time:          types.Time(d.Timestamp),
		})
	}
}

func intervalFromMinutes(minutes int) (types.Interval, bool) {
	for interval, seconds := range SupportedIntervals {
		if seconds == minutes*60 {
			return interval, true
		}
	}

	return "", false
}

func toGlobalWSKLine(symbol string, interval types.Interval, d krakenapi.OHLCData, closed bool) types.KLine {
	return types.KLine{
		Exchange:       types.ExchangeKraken,
		Symbol:         symbol,
		StartTime:      types.Time(d.IntervalBegin),
		EndTime:        types.Time(d.IntervalBegin.Add(interval.Duration() - time.Millisecond)),
		Interval:       interval,
		Open:           d.Open,
		Close:          d.Close,
		High:           d.High,
		Low:            d.Low,
		Volume:         d.Volume,
		QuoteVolume:    d.Volume.Mul(d.VWAP),
		NumberOfTrades: uint64(d.Trades),
		Closed:         closed,
	}
}

// handleOHLCEvent emits the open candle on every update, and the candle as closed once its
// interval is over: when an update of the next interval arrives, or when the interval end has
// passed (see closeDueCandles), since a quiet market sends no update at all.
//
// The snapshot only seeds the open candle; the closed candles it replays are not re-emitted
// on every reconnect.
func (s *Stream) handleOHLCEvent(e *krakenapi.OHLCEvent) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	data := append([]krakenapi.OHLCData(nil), e.Data...)
	sort.Slice(data, func(i, j int) bool { return data[i].IntervalBegin.Before(data[j].IntervalBegin) })

	if e.Type == krakenapi.MessageTypeSnapshot && len(data) > 0 {
		// keep only the newest candle of each symbol and interval
		newest := map[string]krakenapi.OHLCData{}
		for _, d := range data {
			newest[fmt.Sprintf("%s/%d", d.Symbol, d.Interval)] = d
		}

		data = data[:0]
		for _, d := range newest {
			data = append(data, d)
		}
	}

	for _, d := range data {
		symbol, err := s.exchange.symbols.toGlobalSymbol(d.Symbol)
		if err != nil {
			continue
		}

		interval, ok := intervalFromMinutes(d.Interval)
		if !ok {
			continue
		}

		key := candleKey{symbol: symbol, interval: interval}
		st, ok := s.candles[key]
		switch {
		case !ok:
			st = &candleState{data: d}
			s.candles[key] = st

		case d.IntervalBegin.Before(st.data.IntervalBegin):
			// a late update of an older candle
			continue

		case d.IntervalBegin.After(st.data.IntervalBegin):
			if !st.closed {
				s.EmitKLineClosed(toGlobalWSKLine(symbol, interval, st.data, true))
			}
			st.data = d
			st.closed = false

		default:
			if st.closed {
				// an update after the interval end has already closed the candle
				continue
			}
			st.data = d
		}

		s.EmitKLine(toGlobalWSKLine(symbol, interval, st.data, false))
	}
}

// closeDueCandles emits the open candles whose interval is over, by candleCloseGrace, as
// closed.
func (s *Stream) closeDueCandles(now time.Time) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	for key, st := range s.candles {
		if st.closed {
			continue
		}

		if now.Before(st.data.IntervalBegin.Add(key.interval.Duration() + candleCloseGrace)) {
			continue
		}

		st.closed = true
		s.EmitKLineClosed(toGlobalWSKLine(key.symbol, key.interval, st.data, true))
	}
}

func toGlobalExecOrderStatus(status string) types.OrderStatus {
	switch status {
	case krakenapi.ExecOrderStatusPendingNew, krakenapi.ExecOrderStatusNew:
		return types.OrderStatusNew
	case krakenapi.ExecOrderStatusPartiallyFilled:
		return types.OrderStatusPartiallyFilled
	case krakenapi.ExecOrderStatusFilled:
		return types.OrderStatusFilled
	case krakenapi.ExecOrderStatusCanceled:
		return types.OrderStatusCanceled
	case krakenapi.ExecOrderStatusExpired:
		return types.OrderStatusExpired
	}

	return types.OrderStatus(strings.ToUpper(status))
}

func isClosedExecOrderStatus(status string) bool {
	switch status {
	case krakenapi.ExecOrderStatusFilled, krakenapi.ExecOrderStatusCanceled, krakenapi.ExecOrderStatusExpired:
		return true
	}

	return false
}

func (s *Stream) toGlobalExecOrder(st *orderState) (types.Order, error) {
	r := st.report
	symbol, err := s.exchange.symbols.toGlobalSymbol(r.Symbol)
	if err != nil {
		return types.Order{}, err
	}

	flags := ""
	if r.PostOnly != nil && *r.PostOnly {
		flags = krakenapi.OrderFlagPost
	}

	order := types.Order{
		SubmitOrder: types.SubmitOrder{
			ClientOrderID: r.ClientOrderID,
			Symbol:        symbol,
			Side:          toGlobalSide(r.Side),
			Type:          toGlobalOrderType(r.OrderType, flags),
			TimeInForce:   types.TimeInForce(strings.ToUpper(r.TimeInForce)),
		},
		Exchange:       types.ExchangeKraken,
		OrderID:        hashStringID(r.OrderID),
		UUID:           r.OrderID,
		Status:         toGlobalExecOrderStatus(r.OrderStatus),
		OriginalStatus: r.OrderStatus,
		IsWorking:      !isClosedExecOrderStatus(r.OrderStatus),
		CreationTime:   types.Time(st.createdAt),
		UpdateTime:     types.Time(r.Timestamp),
	}

	if r.OrderQty != nil {
		order.Quantity = *r.OrderQty
	}

	if r.LimitPrice != nil {
		order.Price = *r.LimitPrice
	}

	if r.StopPrice != nil {
		order.StopPrice = *r.StopPrice
	}

	if r.CumQty != nil {
		order.ExecutedQuantity = *r.CumQty
	}

	if r.AvgPrice != nil {
		order.AveragePrice = *r.AvgPrice
	}

	return order, nil
}

func (s *Stream) toGlobalExecTrade(st *orderState, r krakenapi.ExecutionReport) (types.Trade, error) {
	symbol, err := s.exchange.symbols.toGlobalSymbol(st.report.Symbol)
	if err != nil {
		return types.Trade{}, err
	}

	side := toGlobalSide(st.report.Side)
	trade := types.Trade{
		ID:            r.TradeID,
		OrderID:       hashStringID(r.OrderID),
		OrderUUID:     r.OrderID,
		Exchange:      types.ExchangeKraken,
		Price:         r.LastPrice,
		Quantity:      r.LastQty,
		QuoteQuantity: r.Cost,
		Symbol:        symbol,
		Side:          side,
		IsBuyer:       side == types.SideTypeBuy,
		IsMaker:       r.LiquidityInd == "m",
		Time:          types.Time(r.Timestamp),
	}

	// the fees are documented to be in the quote currency only
	for _, fee := range r.Fees {
		trade.Fee = trade.Fee.Add(fee.Qty)
		trade.FeeCurrency = s.exchange.symbols.toGlobalCurrency(fee.Asset)
	}

	if trade.FeeCurrency == "" {
		if names, err := s.exchange.symbols.lookup(symbol); err == nil {
			trade.FeeCurrency = names.Quote
		}
	}

	return trade, nil
}

// handleExecutionsEvent merges each execution report into the state of its order, and emits
// the trade (first) and the order update. A report can carry nothing but the order id and the
// status, so an order first seen without its symbol cannot be converted and is skipped.
func (s *Stream) handleExecutionsEvent(e *krakenapi.ExecutionsEvent) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	for _, r := range e.Data {
		if r.OrderID == "" {
			continue
		}

		st, ok := s.orders[r.OrderID]
		if !ok {
			st = &orderState{report: r, createdAt: r.Timestamp}
			s.orders[r.OrderID] = st
		} else {
			st.report.Merge(r)
		}

		if r.ExecType == krakenapi.ExecTypeTrade {
			trade, err := s.toGlobalExecTrade(st, r)
			if err != nil {
				if streamLogLimiter.Allow() {
					log.WithError(err).Errorf("unable to convert the trade of order %s", r.OrderID)
				}
			} else {
				s.EmitTradeUpdate(trade)
			}
		}

		order, err := s.toGlobalExecOrder(st)
		if err != nil {
			if streamLogLimiter.Allow() {
				log.WithError(err).Errorf("unable to convert the order %s", r.OrderID)
			}
			continue
		}

		s.EmitOrderUpdate(order)

		if isClosedExecOrderStatus(st.report.OrderStatus) {
			delete(s.orders, r.OrderID)
		}
	}
}
