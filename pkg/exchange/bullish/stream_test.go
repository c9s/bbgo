package bullish

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/bullish/bullishapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

const testSymbolETH = "ETHUSDC"

// The public fixtures were captured from the live WebSockets on 2026-12-25; the private ones
// follow the AsyncAPI examples of the private data WebSocket.

func readStreamTestData(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	return data
}

func parseTestData(t *testing.T, name string) interface{} {
	t.Helper()
	e, err := parseWebSocketEvent(readStreamTestData(t, name))
	require.NoError(t, err)
	return e
}

func TestParseWebSocketEvent_Control(t *testing.T) {
	_, ok := parseTestData(t, "ws_keepalive_pong.json").(*types.WebsocketPongEvent)
	assert.True(t, ok, "the pong, whose responseCode is a number")

	ack, ok := parseTestData(t, "ws_subscribe_ack.json").(*rpcResponse)
	require.True(t, ok)
	assert.Nil(t, ack.Error)
	assert.Contains(t, ack.Result.Message, "Successfully subscribed")

	nack, ok := parseTestData(t, "ws_subscribe_nack.json").(*rpcResponse)
	require.True(t, ok)
	require.NotNil(t, nack.Error)
	assert.Equal(t, "29013 '1234' is not a valid tradingAccountId ", nack.Error.String())

	e, err := parseWebSocketEvent([]byte(`{"type":"update","dataType":"V9Unknown","data":{}}`))
	assert.NoError(t, err)
	assert.Nil(t, e, "an unknown data type is skipped")
}

func TestParseWebSocketEvent_L2(t *testing.T) {
	e, ok := parseTestData(t, "ws_l2_orderbook.json").(*L2BookEvent)
	require.True(t, ok)
	assert.Equal(t, testSymbol, e.Symbol)
	require.Len(t, e.SequenceNumberRange, 2)
	assert.Equal(t, int64(4234167144), e.SequenceNumberRange[0])

	book := e.toGlobalOrderBook()
	require.Len(t, book.Bids, 3)
	require.Len(t, book.Asks, 3)
	assert.Equal(t, fixedpoint.MustNewFromString("50372.6"), book.Bids[0].Price)
	assert.Equal(t, fixedpoint.MustNewFromString("0.00049063"), book.Bids[0].Volume)
	assert.True(t, book.Bids[0].Price.Compare(book.Bids[1].Price) > 0)
	assert.True(t, book.Asks[0].Price.Compare(book.Bids[0].Price) > 0)
	assert.Equal(t, int64(1798192181607), book.Time.UnixMilli())
}

func TestParseWebSocketEvent_L1(t *testing.T) {
	e, ok := parseTestData(t, "ws_l1_orderbook.json").(*L1BookEvent)
	require.True(t, ok)
	ticker := e.toGlobalBookTicker()
	assert.Equal(t, testSymbol, ticker.Symbol)
	assert.True(t, ticker.Buy.Sign() > 0)
	assert.True(t, ticker.Sell.Compare(ticker.Buy) > 0)
	assert.True(t, ticker.BuySize.Sign() > 0)
}

func TestParseWebSocketEvent_MarketTrades(t *testing.T) {
	snapshot, ok := parseTestData(t, "ws_trades_snapshot.json").(*MarketTradesEvent)
	require.True(t, ok)
	assert.True(t, snapshot.Snapshot)
	assert.Equal(t, testSymbol, snapshot.Symbol)
	require.Len(t, snapshot.Trades, 3)

	update, ok := parseTestData(t, "ws_trades_update.json").(*MarketTradesEvent)
	require.True(t, ok)
	assert.False(t, update.Snapshot)
	require.NotEmpty(t, update.Trades)

	tr := toGlobalMarketTrade(update.Trades[0])
	assert.Equal(t, uint64(100140000131540246), tr.ID)
	assert.Equal(t, types.SideTypeBuy, tr.Side)
	assert.True(t, tr.IsMaker)
	assert.Equal(t, fixedpoint.MustNewFromString("50376.288"), tr.Price)
	assert.Equal(t, tr.Price.Mul(tr.Quantity), tr.QuoteQuantity)
	assert.Equal(t, int64(1798192188280), tr.Time.Time().UnixMilli())
}

func TestParseWebSocketEvent_Private(t *testing.T) {
	orders, ok := parseTestData(t, "ws_orders_snapshot.json").(*OrdersEvent)
	require.True(t, ok)
	assert.True(t, orders.Snapshot)
	require.Len(t, orders.Orders, 2)
	assert.Equal(t, bullishapi.OrderStatusClosed, orders.Orders[1].Status)

	trades, ok := parseTestData(t, "ws_trades_private_snapshot.json").(*TradesEvent)
	require.True(t, ok)
	assert.True(t, trades.Snapshot)
	require.Len(t, trades.Trades, 1)

	orders, ok = parseTestData(t, "ws_orders_update.json").(*OrdersEvent)
	require.True(t, ok)
	assert.False(t, orders.Snapshot)
	require.Len(t, orders.Orders, 1)
	assert.Equal(t, "1798190000000001", orders.Orders[0].ClientOrderID, "from handle")

	trades, ok = parseTestData(t, "ws_trades_private_update.json").(*TradesEvent)
	require.True(t, ok)
	assert.False(t, trades.Snapshot)
	require.Len(t, trades.Trades, 1)

	accounts, ok := parseTestData(t, "ws_asset_accounts_snapshot.json").(*AssetAccountsEvent)
	require.True(t, ok)
	assert.True(t, accounts.Snapshot)
	assert.Len(t, accounts.Accounts, 2)
}

func TestNewPublicPlan(t *testing.T) {
	plan := newPublicPlan([]types.Subscription{
		{Symbol: testSymbol, Channel: types.BookChannel},
		{Symbol: testSymbol, Channel: types.BookChannel, Options: types.SubscribeOptions{Depth: types.DepthLevel5}},
		{Symbol: testSymbolETH, Channel: types.BookTickerChannel},
		{Symbol: testSymbol, Channel: types.MarketTradeChannel},
		{Symbol: testSymbol, Channel: types.KLineChannel, Options: types.SubscribeOptions{Interval: types.Interval1m}},
		{Symbol: testSymbolETH, Channel: types.KLineChannel, Options: types.SubscribeOptions{Interval: types.Interval5m}},
		{Symbol: testSymbol, Channel: types.TickerChannel},
	})

	assert.Equal(t, []map[string]string{
		{paramTopic: topicL2Orderbook, paramSymbol: testSymbol},
		{paramTopic: topicL1Orderbook, paramSymbol: testSymbolETH},
	}, plan.book, "deduplicated")
	assert.Equal(t, []string{testSymbol, testSymbolETH}, plan.tradeSymbols, "market trades and klines both need the trades")
	assert.Equal(t, []types.Interval{types.Interval1m}, plan.klines[testSymbol])
	require.Len(t, plan.unsupported, 1)
	assert.Equal(t, types.TickerChannel, plan.unsupported[0].Channel)
}

func TestStream_CreateEndpoint(t *testing.T) {
	ex, _ := newMockExchange(t, testAccount)

	s := NewStream(ex)
	s.SetPublicOnly()
	s.Subscribe(types.MarketTradeChannel, testSymbol, types.SubscribeOptions{})
	u, err := s.createEndpoint(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "wss://api.exchange.bullish.com/trading-api/v1/market-data/trades", u, "trades only")

	s.Subscribe(types.BookChannel, testSymbol, types.SubscribeOptions{})
	u, err = s.createEndpoint(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "wss://api.exchange.bullish.com/trading-api/v1/market-data/orderbook", u)

	private := NewStream(ex)
	u, err = private.createEndpoint(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "wss://api.exchange.bullish.com/trading-api/v1/private-data?tradingAccountId="+testAccount, u)

	header, err := private.createHeader(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "JWT_COOKIE=jwt", header.Get("Cookie"))

	header, err = s.createHeader(context.Background())
	require.NoError(t, err)
	assert.Nil(t, header, "the public WebSockets are not authenticated")
}

func TestStream_MarketTrades_SnapshotAndReconnect(t *testing.T) {
	ex, _ := newMockExchange(t, testAccount)
	s := NewStream(ex)

	var emitted []uint64
	s.OnMarketTrade(func(trade types.Trade) { emitted = append(emitted, trade.ID) })

	event := func(snapshot bool, ids ...uint64) MarketTradesEvent {
		e := MarketTradesEvent{Snapshot: snapshot, Symbol: testSymbol}
		// newest first, as the snapshot is
		for i := len(ids) - 1; i >= 0; i-- {
			e.Trades = append(e.Trades, bullishapi.MarketTrade{
				Symbol: testSymbol, TradeID: strconv.FormatUint(ids[i], 10), Side: bullishapi.SideBuy,
				Price: fixedpoint.One, Quantity: fixedpoint.One,
			})
		}
		return e
	}

	s.handleMarketTradesEvent(event(true, 1, 2, 3))
	assert.Empty(t, emitted, "the first snapshot is history")

	s.handleMarketTradesEvent(event(false, 4, 5))
	assert.Equal(t, []uint64{4, 5}, emitted, "oldest first")

	s.handleMarketTradesEvent(event(false, 5))
	assert.Equal(t, []uint64{4, 5}, emitted, "a repeated trade is skipped")

	// after a reconnect, the snapshot fills the gap
	s.handleMarketTradesEvent(event(true, 3, 4, 5, 6, 7))
	assert.Equal(t, []uint64{4, 5, 6, 7}, emitted)
}

func TestStream_L2BookEmitsSnapshots(t *testing.T) {
	ex, _ := newMockExchange(t, testAccount)
	s := NewStream(ex)

	var books []types.SliceOrderBook
	s.OnBookSnapshot(func(book types.SliceOrderBook) { books = append(books, book) })
	s.OnBookUpdate(func(book types.SliceOrderBook) { t.Fatal("no book updates: every message is a snapshot") })

	e := parseTestData(t, "ws_l2_orderbook.json").(*L2BookEvent)
	s.dispatchEvent(e)

	next := *e
	next.SequenceNumberRange = []int64{e.SequenceNumberRange[1] + 5, e.SequenceNumberRange[1] + 6}
	s.dispatchEvent(&next) // a gap is logged, the snapshot still emitted

	require.Len(t, books, 2)
	assert.Equal(t, testSymbol, books[0].Symbol)
}

func TestStream_PrivateEvents(t *testing.T) {
	ex, _ := newMockExchange(t, testAccount)
	_, err := ex.QueryMarkets(context.Background())
	require.NoError(t, err)

	s := NewStream(ex)

	var snapshots, updates []types.BalanceMap
	var orders []types.Order
	var trades []types.Trade
	s.OnBalanceSnapshot(func(b types.BalanceMap) { snapshots = append(snapshots, b) })
	s.OnBalanceUpdate(func(b types.BalanceMap) { updates = append(updates, b) })
	s.OnOrderUpdate(func(o types.Order) { orders = append(orders, o) })
	s.OnTradeUpdate(func(tr types.Trade) { trades = append(trades, tr) })

	for _, name := range []string{
		"ws_asset_accounts_snapshot.json", "ws_asset_accounts_update.json",
		"ws_orders_snapshot.json", "ws_trades_private_snapshot.json", "ws_trades_private_update.json",
		"ws_orders_update.json",
	} {
		s.dispatchEvent(parseTestData(t, name))
	}

	require.Len(t, snapshots, 1)
	assert.Equal(t, fixedpoint.MustNewFromString("4"), snapshots[0]["BTC"].Available)
	assert.Equal(t, fixedpoint.MustNewFromString("0.5"), snapshots[0]["BTC"].Locked)
	assert.Contains(t, snapshots[0], "USDC")

	require.Len(t, updates, 1)
	assert.Equal(t, fixedpoint.MustNewFromString("6"), updates[0]["BTC"].Available)
	assert.NotContains(t, updates[0], "USDC", "an update carries the changed asset only")

	// the closed order of the snapshot is history, its open order seeds the state
	require.Len(t, orders, 2)
	assert.Equal(t, types.OrderStatusNew, orders[0].Status)
	assert.Equal(t, types.OrderStatusFilled, orders[1].Status)
	assert.Equal(t, uint64(392883006043848705), orders[1].OrderID)

	require.Len(t, trades, 1, "the trade snapshot replays old fills and is not emitted")
	assert.Equal(t, uint64(100014000000000118), trades[0].ID)
	assert.Equal(t, uint64(392883006043848705), trades[0].OrderID)
	assert.Equal(t, fixedpoint.MustNewFromString("66.8582"), trades[0].Fee)
	assert.Equal(t, "USDC", trades[0].FeeCurrency, "from the cached market")
}

// wsServer is a local stand-in for the Bullish WebSockets: it records the subscriptions of each
// path and answers them with the given messages.
type wsServer struct {
	t *testing.T

	mu      sync.Mutex
	subs    map[string][]map[string]string
	cookies map[string]string
	replies map[string][]string
}

func (w *wsServer) handler(rw http.ResponseWriter, r *http.Request) {
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	conn, err := upgrader.Upgrade(rw, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	w.mu.Lock()
	w.cookies[r.URL.Path] = r.Header.Get("Cookie")
	w.mu.Unlock()

	for {
		var req rpcRequest
		if err := conn.ReadJSON(&req); err != nil {
			return
		}

		if req.Method != "subscribe" {
			continue
		}

		w.mu.Lock()
		w.subs[r.URL.Path] = append(w.subs[r.URL.Path], req.Params)
		replies := w.replies[req.Params["topic"]]
		w.mu.Unlock()

		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"jsonrpc":"2.0","id":"`+req.ID+`","result":{"responseCode":"200","responseCodeName":"OK","message":"Successfully subscribed"}}`))
		for _, reply := range replies {
			_ = conn.WriteMessage(websocket.TextMessage, []byte(reply))
		}
	}
}

func newWSServer(t *testing.T, replies map[string][]string) (*wsServer, string) {
	w := &wsServer{t: t, subs: map[string][]map[string]string{}, cookies: map[string]string{}, replies: replies}
	srv := httptest.NewServer(http.HandlerFunc(w.handler))
	t.Cleanup(srv.Close)
	return w, "ws" + strings.TrimPrefix(srv.URL, "http")
}

func (w *wsServer) subscriptions(path string) []map[string]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]map[string]string(nil), w.subs[path]...)
}

func TestStream_PublicUsesTwoWebSockets(t *testing.T) {
	update := string(readStreamTestData(t, "ws_trades_update.json"))
	w, wsURL := newWSServer(t, map[string][]string{
		"l2Orderbook":     {string(readStreamTestData(t, "ws_l2_orderbook.json"))},
		"anonymousTrades": {string(readStreamTestData(t, "ws_trades_snapshot.json")), update},
	})

	ex, _ := newMockExchange(t, testAccount)
	ex.wsBaseURL = wsURL

	s := NewStream(ex)
	s.SetPublicOnly()
	s.Subscribe(types.BookChannel, testSymbol, types.SubscribeOptions{})
	s.Subscribe(types.KLineChannel, testSymbol, types.SubscribeOptions{Interval: types.Interval1m})

	books := make(chan types.SliceOrderBook, 10)
	trades := make(chan types.Trade, 100)
	s.OnBookSnapshot(func(book types.SliceOrderBook) { books <- book })
	s.OnMarketTrade(func(trade types.Trade) { trades <- trade })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, s.Connect(ctx))
	defer s.Close()

	select {
	case book := <-books:
		assert.Equal(t, testSymbol, book.Symbol)
	case <-ctx.Done():
		t.Fatal("no book")
	}

	select {
	case trade := <-trades:
		assert.Equal(t, uint64(100140000131540246), trade.ID, "the update; the snapshot is history")
	case <-ctx.Done():
		t.Fatal("no trade")
	}

	assert.Equal(t, []map[string]string{{paramTopic: topicL2Orderbook, paramSymbol: testSymbol}},
		w.subscriptions("/trading-api/v1/market-data/orderbook"))
	assert.Equal(t, []map[string]string{{paramTopic: topicAnonymousTrades, paramSymbol: testSymbol}},
		w.subscriptions("/trading-api/v1/market-data/trades"))
	assert.Len(t, s.klineDrivers, 1)
}

func TestStream_PrivateAuthenticatesWithTheJWTCookie(t *testing.T) {
	w, wsURL := newWSServer(t, map[string][]string{
		"assetAccounts": {string(readStreamTestData(t, "ws_asset_accounts_snapshot.json"))},
	})

	ex, _ := newMockExchange(t, testAccount)
	ex.wsBaseURL = wsURL

	s := NewStream(ex)
	authed := make(chan struct{}, 1)
	balances := make(chan types.BalanceMap, 1)
	s.OnAuth(func() { authed <- struct{}{} })
	s.OnBalanceSnapshot(func(b types.BalanceMap) { balances <- b })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, s.Connect(ctx))
	defer s.Close()

	select {
	case <-authed:
	case <-ctx.Done():
		t.Fatal("not authenticated")
	}

	select {
	case b := <-balances:
		assert.Contains(t, b, "BTC")
	case <-ctx.Done():
		t.Fatal("no balance snapshot")
	}

	path := "/trading-api/v1/private-data"
	w.mu.Lock()
	cookie := w.cookies[path]
	w.mu.Unlock()
	assert.Equal(t, "JWT_COOKIE=jwt", cookie)
	assert.Equal(t, []map[string]string{
		{paramTopic: topicTrades, paramTradingAccountID: testAccount},
		{paramTopic: topicOrders, paramTradingAccountID: testAccount},
		{paramTopic: topicAssetAccounts, paramTradingAccountID: testAccount},
	}, w.subscriptions(path))
}
