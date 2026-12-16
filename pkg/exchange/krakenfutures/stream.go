package krakenfutures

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
	"github.com/c9s/bbgo/pkg/exchange/krakenfutures/krakenfuturesapi"
	"github.com/c9s/bbgo/pkg/exchange/retry"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

const (
	// pingInterval is how often the application level ping is sent.
	pingInterval = 30 * time.Second

	// writeTimeout bounds every frame the stream writes.
	writeTimeout = 10 * time.Second

	// defaultBookDepth is the book depth when the subscription does not ask for one.
	defaultBookDepth = 100

	// candleCloseGrace is how long after its interval end an open candle is closed when no
	// update of the next interval has arrived.
	candleCloseGrace = 2 * time.Second

	// balanceRefreshDelay coalesces the balance updates of one trade into one REST query.
	balanceRefreshDelay = 500 * time.Millisecond
)

// wsIntervals are the ohlc intervals of the Unified WebSocket, in minutes. The charts api also
// has 12h, the WebSocket does not.
var wsIntervals = map[types.Interval]int{
	types.Interval1m:  1,
	types.Interval5m:  5,
	types.Interval15m: 15,
	types.Interval30m: 30,
	types.Interval1h:  60,
	types.Interval4h:  240,
	types.Interval1d:  1440,
	types.Interval1w:  10080,
}

// streamLogLimiter keeps a malformed feed from flooding the log.
var streamLogLimiter = rate.NewLimiter(rate.Every(time.Minute), 1)

// interface implementations, checked at compile time
var _ types.Stream = (*Stream)(nil)

// Stream is the Unified WebSocket stream (uws.kraken.com/v2) of the derivatives markets. It
// replaces the Derivatives WebSocket v1, which is retired on 2027-03-01. Its messages are in the
// Spot WebSocket v2 format, with asset_class derivatives, and are decoded by the krakenapi
// package of the spot exchange.
//
// The private channels take a token from the Spot REST GetWebSocketsToken, minted with a Kraken
// (spot) api key: a Derivatives api key cannot mint it. See Exchange.SetWebSocketCredentials.
//
//go:generate callbackgen -type Stream -interface
type Stream struct {
	types.StandardStream

	exchange *Exchange

	// writeMu serializes the frames written by the stream.
	writeMu sync.Mutex

	// stateMu guards the per-connection state below, reset on disconnect.
	stateMu sync.Mutex

	// books is the local order book of each symbol, needed to truncate the book to the
	// subscribed depth: the levels pushed out of it are not removed by the server.
	books map[string]*localBook

	// bookDepths is the subscribed book depth of each contract symbol.
	bookDepths map[string]int

	// candles is the open candle of each symbol and interval.
	candles map[candleKey]*candleState

	// orders is the merged state of each order seen on the executions channel, by order id.
	orders map[string]*orderState

	// positionsSeen is set once the positions channel has sent its first message.
	positionsSeen bool

	balanceRefreshC chan struct{}

	// lastCandleCheck is when closeDueCandles last ran; only the dispatcher touches it.
	lastCandleCheck time.Time

	bookEventCallbacks       []func(e *krakenapi.BookEvent)
	tickerEventCallbacks     []func(e *krakenapi.TickerEvent)
	tradeEventCallbacks      []func(e *krakenapi.TradeEvent)
	ohlcEventCallbacks       []func(e *krakenapi.OHLCEvent)
	executionsEventCallbacks []func(e *krakenapi.ExecutionsEvent)
	balancesEventCallbacks   []func(e *krakenapi.BalancesEvent)
	positionsEventCallbacks  []func(e *krakenapi.PositionsEvent)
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
	data   krakenapi.OHLCData
	closed bool
}

type orderState struct {
	report    krakenapi.ExecutionReport
	createdAt time.Time
}

func NewStream(ex *Exchange) *Stream {
	s := &Stream{
		StandardStream:  types.NewStandardStream(),
		exchange:        ex,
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
	s.OnPositionsEvent(s.handlePositionsEvent)
	s.OnResponse(s.handleResponse)

	s.OnConnect(s.handleConnect)
	s.OnDisconnect(s.resetState)
	s.OnAuth(func() {
		go s.emitBalanceSnapshot()
	})

	return s
}

// parseWebSocketMessage maps the pong and heartbeat frames to types.WebsocketPongEvent, so that
// they are not emitted as raw messages.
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
		return krakenfuturesapi.PublicWebSocketURL, nil
	}

	return krakenfuturesapi.PrivateWebSocketURL, nil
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
	s.positionsSeen = false
}

func (s *Stream) dispatchEvent(e interface{}) {
	// the candles whose interval is over are checked on any message, at most once per second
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
	case *krakenapi.PositionsEvent:
		s.EmitPositionsEvent(et)
	case *types.WebsocketPongEvent, *krakenapi.StatusEvent, nil:
	default:
		log.Debugf("skip dispatching kraken futures websocket message of type %T", e)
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
		go s.balanceRefresher(ctx)

		if s.exchange.wsClient == nil {
			// without a token there are no private channels: the balances still come from
			// REST, but no order or trade updates
			log.Error("krakenfutures: no Kraken (spot) api key for the websocket token, the private channels are not subscribed; see SetWebSocketCredentials")
			go s.emitBalanceSnapshot()
			return
		}

		go s.subscribePrivateChannels(ctx, conn)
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

// bookDepth returns the smallest book depth that covers the requested depth.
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
// and depth or interval, each listing its contracts. It also returns the book depth of each
// contract symbol.
func (s *Stream) buildPublicSubscriptions(subs []types.Subscription) ([]krakenapi.WebSocketRequest, map[string]int) {
	type key struct {
		channel  string
		depth    int
		interval int
	}

	symbols := map[key][]string{}
	depths := map[string]int{}

	for _, sub := range subs {
		local, err := s.exchange.symbols.toLocalSymbol(sub.Symbol)
		if err != nil {
			log.WithError(err).Errorf("unable to subscribe %s %s", sub.Channel, sub.Symbol)
			continue
		}

		var k key
		switch sub.Channel {
		case types.BookChannel:
			k = key{channel: krakenapi.ChannelBook, depth: bookDepth(sub.Options.Depth)}
			depths[local] = k.depth

		case types.BookTickerChannel:
			k = key{channel: krakenapi.ChannelTicker}

		case types.MarketTradeChannel:
			k = key{channel: krakenapi.ChannelTrade}

		case types.KLineChannel:
			minutes, ok := wsIntervals[sub.Options.Interval]
			if !ok {
				log.Errorf("krakenfutures: the websocket has no %s klines, unable to subscribe %s", sub.Options.Interval, sub.Symbol)
				continue
			}

			k = key{channel: krakenapi.ChannelOHLC, interval: minutes}

		default:
			log.Errorf("krakenfutures: unsupported public channel %s", sub.Channel)
			continue
		}

		symbols[k] = append(symbols[k], local)
	}

	requests := make([]krakenapi.WebSocketRequest, 0, len(symbols))
	for k, syms := range symbols {
		sort.Strings(syms)
		requests = append(requests, krakenapi.WebSocketRequest{
			Method: krakenapi.MethodSubscribe,
			Params: &krakenapi.SubscribeParams{
				Channel:    k.channel,
				AssetClass: krakenapi.AssetClassDerivatives,
				Symbol:     syms,
				Depth:      k.depth,
				Interval:   k.interval,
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

// privateSubscriptions returns the subscriptions of the private channels: the executions (with
// the open orders, the trades are synced over REST), the positions, and the balances, whose
// updates trigger a REST refresh. balances is account wide and takes no asset_class.
func privateSubscriptions(token string) []krakenapi.WebSocketRequest {
	yes, no := true, false
	return []krakenapi.WebSocketRequest{
		{
			Method: krakenapi.MethodSubscribe,
			Params: &krakenapi.SubscribeParams{
				Channel:    krakenapi.ChannelExecutions,
				AssetClass: krakenapi.AssetClassDerivatives,
				Token:      token,
				SnapOrders: &yes,
				SnapTrades: &no,
			},
		},
		{
			Method: krakenapi.MethodSubscribe,
			Params: &krakenapi.SubscribeParams{
				Channel:    krakenapi.ChannelPositions,
				AssetClass: krakenapi.AssetClassDerivatives,
				Token:      token,
				WithMargin: &yes,
			},
		},
		{
			Method: krakenapi.MethodSubscribe,
			Params: &krakenapi.SubscribeParams{
				Channel:  krakenapi.ChannelBalances,
				Token:    token,
				Snapshot: &no,
			},
		},
	}
}

// subscribePrivateChannels mints a token and subscribes the private channels. It runs in its
// own goroutine, so that the REST call does not hold up the connection; the executions
// acknowledgement emits the auth event.
func (s *Stream) subscribePrivateChannels(ctx context.Context, conn *websocket.Conn) {
	var token string
	err := retry.GeneralBackoff(ctx, func() error {
		resp, err := s.exchange.wsClient.NewGetWebSocketsTokenRequest().Do(ctx)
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

	for _, req := range privateSubscriptions(token) {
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
		log.Errorf("kraken futures subscription to %s %s failed: %s", result.Channel, result.Symbol, resp.Error)

		// a failed executions subscription leaves the stream unauthenticated; a new
		// connection gets a new token
		if result.Channel == krakenapi.ChannelExecutions {
			s.Reconnect()
		}
		return
	}

	for _, w := range result.Warnings {
		log.Debugf("kraken futures subscription to %s warning: %s", result.Channel, w)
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

// balanceRefresher re-reads the wallet over REST after balance updates and fills: the balances
// channel covers every wallet of the Kraken account, spot included, and does not report the
// margin available, so the REST wallet remains the source of truth. It runs for the lifetime of
// one connection.
func (s *Stream) balanceRefresher(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.balanceRefreshC:
		}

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

func (s *Stream) requestBalanceRefresh() {
	select {
	case s.balanceRefreshC <- struct{}{}:
	default:
	}
}

func (s *Stream) handleBalancesEvent(e *krakenapi.BalancesEvent) {
	if e.Type == krakenapi.MessageTypeUpdate {
		s.requestBalanceRefresh()
	}
}

// handlePositionsEvent emits the positions. Every message carries all the open positions. The
// live channel sends no type (the docs say snapshot / update), so the first message of a
// connection is emitted as the snapshot and the others as updates.
func (s *Stream) handlePositionsEvent(e *krakenapi.PositionsEvent) {
	if e.Error != "" {
		log.Errorf("kraken futures positions channel: %s", e.Error)
		return
	}

	s.stateMu.Lock()
	first := !s.positionsSeen
	s.positionsSeen = true
	s.stateMu.Unlock()

	positions := types.FuturesPositionMap{}
	for _, p := range e.Data.Futures {
		symbol, err := s.exchange.symbols.toGlobalSymbol(p.Tradeable)
		if err != nil {
			continue
		}

		positions[types.NewPositionKey(symbol, positionSideOf(p.Size))] = s.toGlobalFuturesPosition(symbol, p, e.Data.Time)
	}

	if first || e.Type == krakenapi.MessageTypeSnapshot {
		s.EmitFuturesPositionSnapshot(positions)
		return
	}

	s.EmitFuturesPositionUpdate(positions)
}

func positionSideOf(size fixedpoint.Value) types.PositionType {
	if size.Sign() < 0 {
		return types.PositionShort
	}

	return types.PositionLong
}

func (s *Stream) toGlobalFuturesPosition(symbol string, p krakenapi.FuturesPosition, t time.Time) types.FuturesPosition {
	pos := types.FuturesPosition{
		Symbol:       symbol,
		Base:         p.Size,
		Quote:        p.Size.Neg().Mul(p.EntryPrice),
		AverageCost:  p.EntryPrice,
		Isolated:     p.MaxFixedLeverage.Sign() > 0,
		UpdateTime:   t.UnixMilli(),
		PositionSide: positionSideOf(p.Size),
		PositionRisk: &types.PositionRisk{
			Exchange:         types.ExchangeKrakenFutures,
			Symbol:           symbol,
			PositionSide:     positionSideOf(p.Size),
			EntryPrice:       p.EntryPrice,
			MarkPrice:        p.MarkPrice,
			PositionAmount:   p.Size,
			UnrealizedPnL:    p.PnL,
			LiquidationPrice: p.LiquidationPrice,
			InitialMargin:    p.InitialMargin,
			MaintMargin:      p.MaintMargin,
			Notional:         p.Size.Abs().Mul(p.MarkPrice),
			MarginAsset:      feeCurrency,
			UpdateTime:       types.MillisecondTimestamp(t),
		},
	}

	if i, err := s.exchange.symbols.lookup(symbol); err == nil {
		pos.BaseCurrency = toGlobalCurrency(i.Base)
		pos.QuoteCurrency = toGlobalCurrency(i.Quote)
		pos.Market = toGlobalMarket(i)
	}

	return pos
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
// depth after each update, and emits the levels cut off as removals. The CRC32 checksum is not
// verified: it is computed over the number text as the server wrote it, which
// fixedpoint.Value does not keep.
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

		side := toGlobalSide(string(d.Side))
		s.EmitMarketTrade(types.Trade{
			ID:            d.TradeID,
			Exchange:      types.ExchangeKrakenFutures,
			Price:         d.Price,
			Quantity:      d.Qty,
			QuoteQuantity: d.Price.Mul(d.Qty),
			Symbol:        symbol,
			Side:          side,
			IsBuyer:       side == types.SideTypeBuy,
			Time:          types.Time(d.Timestamp),
			IsFutures:     true,
		})
	}
}

func intervalFromMinutes(minutes int) (types.Interval, bool) {
	for interval, m := range wsIntervals {
		if m == minutes {
			return interval, true
		}
	}

	return "", false
}

func toGlobalWSKLine(symbol string, interval types.Interval, d krakenapi.OHLCData, closed bool) types.KLine {
	return types.KLine{
		Exchange:       types.ExchangeKrakenFutures,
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
// passed (see closeDueCandles). The snapshot only seeds the open candle.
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
			continue

		case d.IntervalBegin.After(st.data.IntervalBegin):
			if !st.closed {
				s.EmitKLineClosed(toGlobalWSKLine(symbol, interval, st.data, true))
			}
			st.data = d
			st.closed = false

		default:
			if st.closed {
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

// toGlobalWSOrderType converts the order types of the executions channel: limit, market,
// stop-loss, stop-loss-limit, take-profit, take-profit-limit, ...
func toGlobalWSOrderType(orderType string, postOnly bool) types.OrderType {
	switch orderType {
	case "limit", "iceberg":
		if postOnly {
			return types.OrderTypeLimitMaker
		}
		return types.OrderTypeLimit
	case "market", "settle-position":
		return types.OrderTypeMarket
	case "stop-loss", "trailing-stop":
		return types.OrderTypeStopMarket
	case "stop-loss-limit", "trailing-stop-limit":
		return types.OrderTypeStopLimit
	case "take-profit":
		return types.OrderTypeTakeProfitMarket
	case "take-profit-limit":
		return types.OrderTypeTakeProfit
	}

	return types.OrderType(strings.ToUpper(orderType))
}

func (s *Stream) toGlobalExecOrder(st *orderState) (types.Order, error) {
	r := st.report
	symbol, err := s.exchange.symbols.toGlobalSymbol(r.Symbol)
	if err != nil {
		return types.Order{}, err
	}

	postOnly := r.PostOnly != nil && *r.PostOnly
	order := types.Order{
		SubmitOrder: types.SubmitOrder{
			ClientOrderID: r.ClientOrderID,
			Symbol:        symbol,
			Side:          toGlobalSide(string(r.Side)),
			Type:          toGlobalWSOrderType(string(r.OrderType), postOnly),
			TimeInForce:   types.TimeInForce(strings.ToUpper(r.TimeInForce)),
			ReduceOnly:    r.ReduceOnly != nil && *r.ReduceOnly,
		},
		Exchange:       types.ExchangeKrakenFutures,
		OrderID:        hashStringID(r.OrderID),
		UUID:           r.OrderID,
		Status:         toGlobalExecOrderStatus(r.OrderStatus),
		OriginalStatus: r.OrderStatus,
		IsWorking:      !isClosedExecOrderStatus(r.OrderStatus),
		IsFutures:      true,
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

// toGlobalExecTrade converts a fill. Its id is the hash of exec_id, the execution UUID, as for
// the trades of the history api, so that a trade seen on both is the same trade.
func (s *Stream) toGlobalExecTrade(st *orderState, r krakenapi.ExecutionReport) (types.Trade, error) {
	symbol, err := s.exchange.symbols.toGlobalSymbol(st.report.Symbol)
	if err != nil {
		return types.Trade{}, err
	}

	id := r.TradeID
	if r.ExecID != "" {
		id = hashStringID(r.ExecID)
	}

	quote := r.Cost
	if quote.IsZero() {
		quote = r.LastPrice.Mul(r.LastQty)
	}

	side := toGlobalSide(string(st.report.Side))
	trade := types.Trade{
		ID:            id,
		OrderID:       hashStringID(r.OrderID),
		OrderUUID:     r.OrderID,
		Exchange:      types.ExchangeKrakenFutures,
		Price:         r.LastPrice,
		Quantity:      r.LastQty,
		QuoteQuantity: quote,
		Symbol:        symbol,
		Side:          side,
		IsBuyer:       side == types.SideTypeBuy,
		IsMaker:       r.LiquidityInd == "m",
		Time:          types.Time(r.Timestamp),
		FeeCurrency:   feeCurrency,
		IsFutures:     true,
	}

	for _, fee := range r.Fees {
		trade.Fee = trade.Fee.Add(fee.Qty)
		trade.FeeCurrency = toGlobalCurrency(fee.Asset)
	}

	return trade, nil
}

// handleExecutionsEvent merges each execution report into the state of its order, and emits
// the trade (first) and the order update. Derivatives report the fill that completes an order
// as a trade with order_status filled, without a separate filled event.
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
				s.requestBalanceRefresh()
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
