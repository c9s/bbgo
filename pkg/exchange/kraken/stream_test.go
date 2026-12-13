package kraken

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/kraken/krakenapi"
	"github.com/c9s/bbgo/pkg/types"
)

func newTestStream(t *testing.T) *Stream {
	t.Helper()

	ex, _ := newTestExchange(t)
	preloadSymbols(t, ex)
	return NewStream(ex, ex.client)
}

func parse(t *testing.T, message string) interface{} {
	t.Helper()

	e, err := parseWebSocketMessage([]byte(message))
	require.NoError(t, err)
	return e
}

func TestParseWebSocketMessage_PongAndHeartbeat(t *testing.T) {
	assert.IsType(t, &types.WebsocketPongEvent{}, parse(t, `{"method":"pong","req_id":1}`))
	assert.IsType(t, &types.WebsocketPongEvent{}, parse(t, `{"channel":"heartbeat"}`))
}

func TestBuildPublicSubscriptions(t *testing.T) {
	s := newTestStream(t)

	requests, depths := s.buildPublicSubscriptions([]types.Subscription{
		{Channel: types.BookChannel, Symbol: "BTCUSD", Options: types.SubscribeOptions{Depth: types.DepthLevelFull}},
		{Channel: types.BookChannel, Symbol: "ETHUSDT", Options: types.SubscribeOptions{Depth: types.DepthLevel5}},
		{Channel: types.KLineChannel, Symbol: "BTCUSD", Options: types.SubscribeOptions{Interval: types.Interval1m}},
		{Channel: types.KLineChannel, Symbol: "ETHUSDT", Options: types.SubscribeOptions{Interval: types.Interval1m}},
		{Channel: types.MarketTradeChannel, Symbol: "BTCUSD"},
		{Channel: types.BookTickerChannel, Symbol: "BTCUSD"},
		{Channel: types.KLineChannel, Symbol: "BTCUSD", Options: types.SubscribeOptions{Interval: types.Interval3m}}, // unsupported
		{Channel: types.MarketTradeChannel, Symbol: "DOGEUSD"},                                                       // unknown
	})

	assert.Equal(t, map[string]int{"BTC/USD": 1000, "ETH/USDT": 10}, depths)

	var params []krakenapi.SubscribeParams
	for _, r := range requests {
		assert.Equal(t, krakenapi.MethodSubscribe, r.Method)
		params = append(params, *r.Params)
	}

	assert.Equal(t, []krakenapi.SubscribeParams{
		{Channel: "book", Symbol: []string{"ETH/USDT"}, Depth: 10},
		{Channel: "book", Symbol: []string{"BTC/USD"}, Depth: 1000},
		{Channel: "ohlc", Symbol: []string{"BTC/USD", "ETH/USDT"}, Interval: 1},
		{Channel: "ticker", Symbol: []string{"BTC/USD"}},
		{Channel: "trade", Symbol: []string{"BTC/USD"}},
	}, params)
}

func TestStream_Book(t *testing.T) {
	s := newTestStream(t)
	s.bookDepths = map[string]int{"BTC/USD": 3}

	var snapshots, updates []types.SliceOrderBook
	s.OnBookSnapshot(func(book types.SliceOrderBook) { snapshots = append(snapshots, book) })
	s.OnBookUpdate(func(book types.SliceOrderBook) { updates = append(updates, book) })

	s.dispatchEvent(parse(t, `{"channel":"book","type":"snapshot","data":[{"symbol":"BTC/USD",
		"bids":[{"price":100.3,"qty":1},{"price":100.2,"qty":2},{"price":100.1,"qty":3}],
		"asks":[{"price":100.5,"qty":1},{"price":100.6,"qty":2},{"price":100.7,"qty":3}],
		"checksum":1,"timestamp":"2023-10-06T17:35:55.440295Z"}]}`))

	require.Len(t, snapshots, 1)
	assert.Equal(t, "BTCUSD", snapshots[0].Symbol)
	assert.Len(t, snapshots[0].Bids, 3)

	// a new best bid pushes 100.1 out of the 3 levels: Kraken sends no removal for it
	s.dispatchEvent(parse(t, `{"channel":"book","type":"update","data":[{"symbol":"BTC/USD",
		"bids":[{"price":100.4,"qty":5}],"asks":[{"price":100.6,"qty":0}],
		"checksum":2,"timestamp":"2023-10-06T17:35:56Z"}]}`))

	require.Len(t, updates, 1)
	u := updates[0]
	assert.Equal(t, "BTCUSD", u.Symbol)
	assert.Equal(t, types.PriceVolumeSlice{
		{Price: num("100.4"), Volume: num("5")},
		{Price: num("100.1")}, // the truncated level, as a removal
	}, u.Bids)
	assert.Equal(t, types.PriceVolumeSlice{{Price: num("100.6")}}, u.Asks)

	lb := s.books["BTCUSD"]
	assert.Equal(t, types.PriceVolumeSlice{
		{Price: num("100.4"), Volume: num("5")},
		{Price: num("100.3"), Volume: num("1")},
		{Price: num("100.2"), Volume: num("2")},
	}, lb.book.Bids)
	assert.Len(t, lb.book.Asks, 2)

	// the state is per connection
	s.resetState()
	s.dispatchEvent(parse(t, `{"channel":"book","type":"update","data":[{"symbol":"BTC/USD","bids":[{"price":1,"qty":1}],"asks":[]}]}`))
	assert.Len(t, updates, 1, "an update before the snapshot is dropped")
}

func TestStream_OHLC(t *testing.T) {
	s := newTestStream(t)

	var open, closed []types.KLine
	s.OnKLine(func(k types.KLine) { open = append(open, k) })
	s.OnKLineClosed(func(k types.KLine) { closed = append(closed, k) })

	candle := func(typ, begin, close string) string {
		return `{"channel":"ohlc","type":"` + typ + `","data":[{"symbol":"BTC/USD","open":100,"high":110,"low":90,"close":` + close +
			`,"trades":3,"volume":2,"vwap":100,"interval_begin":"` + begin + `","interval":1}]}`
	}

	// the snapshot only seeds the open candle
	s.handleOHLCEvent(parse(t, `{"channel":"ohlc","type":"snapshot","data":[
		{"symbol":"BTC/USD","open":1,"high":1,"low":1,"close":1,"trades":1,"volume":1,"vwap":1,"interval_begin":"2023-10-04T15:29:00Z","interval":1},
		{"symbol":"BTC/USD","open":100,"high":110,"low":90,"close":101,"trades":3,"volume":2,"vwap":100,"interval_begin":"2023-10-04T15:30:00Z","interval":1}]}`).(*krakenapi.OHLCEvent))
	assert.Empty(t, closed)
	require.Len(t, open, 1)
	assert.Equal(t, time.Date(2023, 10, 4, 15, 30, 0, 0, time.UTC), open[0].StartTime.Time())
	assert.False(t, open[0].Closed)

	s.handleOHLCEvent(parse(t, candle("update", "2023-10-04T15:30:00Z", "102")).(*krakenapi.OHLCEvent))
	assert.Empty(t, closed)
	assert.Equal(t, num("102"), open[len(open)-1].Close)

	// an update of the next interval closes the open candle
	s.handleOHLCEvent(parse(t, candle("update", "2023-10-04T15:31:00Z", "103")).(*krakenapi.OHLCEvent))
	require.Len(t, closed, 1)
	assert.Equal(t, num("102"), closed[0].Close)
	assert.True(t, closed[0].Closed)
	assert.Equal(t, types.Interval1m, closed[0].Interval)
	assert.Equal(t, num("200"), closed[0].QuoteVolume)

	// a late update of the older candle is dropped
	n := len(open)
	s.handleOHLCEvent(parse(t, candle("update", "2023-10-04T15:30:00Z", "999")).(*krakenapi.OHLCEvent))
	assert.Len(t, open, n)

	// without an update, the candle is closed when its interval is over, after a grace period
	s.closeDueCandles(time.Date(2023, 10, 4, 15, 32, 1, 0, time.UTC))
	assert.Len(t, closed, 1)
	s.closeDueCandles(time.Date(2023, 10, 4, 15, 32, 2, 0, time.UTC))
	require.Len(t, closed, 2)
	assert.Equal(t, num("103"), closed[1].Close)

	// and is not closed twice, nor reopened by a late update of the same interval
	s.closeDueCandles(time.Date(2023, 10, 4, 15, 33, 0, 0, time.UTC))
	s.handleOHLCEvent(parse(t, candle("update", "2023-10-04T15:31:00Z", "104")).(*krakenapi.OHLCEvent))
	assert.Len(t, closed, 2)

	// the next interval starts a new candle
	s.handleOHLCEvent(parse(t, candle("update", "2023-10-04T15:33:00Z", "105")).(*krakenapi.OHLCEvent))
	assert.Len(t, closed, 2)
	assert.Equal(t, num("105"), open[len(open)-1].Close)
}

func TestStream_Executions(t *testing.T) {
	s := newTestStream(t)

	var orders []types.Order
	var trades []types.Trade
	var sequence []string
	s.OnOrderUpdate(func(o types.Order) { orders = append(orders, o); sequence = append(sequence, "order") })
	s.OnTradeUpdate(func(tr types.Trade) { trades = append(trades, tr); sequence = append(sequence, "trade") })

	// the examples of the executions channel reference
	s.dispatchEvent(parse(t, `{"channel":"executions","type":"update","data":[{"order_id":"OK4GJX-KSTLS-7DZZO5","order_userref":3,
		"symbol":"BTC/USD","order_qty":0.005,"cum_cost":0.0,"time_in_force":"GTC","exec_type":"pending_new","side":"sell",
		"order_type":"limit","limit_price_type":"static","limit_price":26500.0,"stop_price":0.0,"order_status":"pending_new",
		"fee_usd_equiv":0.0,"fee_ccy_pref":"fciq","timestamp":"2023-09-22T10:33:05.709950Z"}],"sequence":8}`))
	s.dispatchEvent(parse(t, `{"channel":"executions","type":"update","data":[{"timestamp":"2023-09-22T10:33:05.709982Z",
		"order_status":"new","exec_type":"new","order_userref":3,"order_id":"OK4GJX-KSTLS-7DZZO5"}],"sequence":9}`))
	s.dispatchEvent(parse(t, `{"channel":"executions","type":"update","data":[{"order_id":"OK4GJX-KSTLS-7DZZO5","order_userref":3,
		"exec_id":"TGBB7L-HT5LX-J3BZ4A","exec_type":"trade","trade_id":62887576,"symbol":"BTC/USD","side":"sell","last_qty":0.005,
		"last_price":26599.9,"liquidity_ind":"t","cost":132.9995,"order_type":"limit","timestamp":"2023-09-22T10:33:05.709993Z",
		"order_status":"filled","cum_qty":0.005,"cum_cost":132.9995,"avg_price":26599.9,"fee_usd_equiv":0.3458,
		"fees":[{"asset":"USD","qty":0.3458}]}],"sequence":10}`))

	require.Len(t, orders, 3)
	assert.Equal(t, []string{"order", "order", "trade", "order"}, sequence, "the trade is emitted before its order update")

	o := orders[1]
	assert.Equal(t, "OK4GJX-KSTLS-7DZZO5", o.UUID)
	assert.Equal(t, hashStringID("OK4GJX-KSTLS-7DZZO5"), o.OrderID)
	assert.Equal(t, "BTCUSD", o.Symbol, "the new event has no symbol, it comes from the merged state")
	assert.Equal(t, types.SideTypeSell, o.Side)
	assert.Equal(t, types.OrderTypeLimit, o.Type)
	assert.Equal(t, num("26500"), o.Price)
	assert.Equal(t, num("0.005"), o.Quantity)
	assert.Equal(t, types.OrderStatusNew, o.Status)
	assert.True(t, o.IsWorking)
	assert.Equal(t, time.Date(2023, 9, 22, 10, 33, 5, 709950000, time.UTC), o.CreationTime.Time())

	filled := orders[2]
	assert.Equal(t, types.OrderStatusFilled, filled.Status)
	assert.Equal(t, num("0.005"), filled.ExecutedQuantity)
	assert.Equal(t, num("26599.9"), filled.AveragePrice)
	assert.False(t, filled.IsWorking)

	require.Len(t, trades, 1)
	tr := trades[0]
	assert.Equal(t, uint64(62887576), tr.ID)
	assert.Equal(t, "OK4GJX-KSTLS-7DZZO5", tr.OrderUUID)
	assert.Equal(t, "BTCUSD", tr.Symbol)
	assert.Equal(t, num("26599.9"), tr.Price)
	assert.Equal(t, num("0.005"), tr.Quantity)
	assert.Equal(t, num("132.9995"), tr.QuoteQuantity)
	assert.Equal(t, num("0.3458"), tr.Fee)
	assert.Equal(t, "USD", tr.FeeCurrency)
	assert.False(t, tr.IsMaker)
	assert.False(t, tr.IsBuyer)

	assert.Empty(t, s.orders, "a closed order is dropped from the state")

	// an order first seen without its symbol cannot be converted
	s.dispatchEvent(parse(t, `{"channel":"executions","type":"update","data":[{"order_id":"OXXXXX-XXXXX-XXXXXX","order_status":"canceled","exec_type":"canceled"}]}`))
	assert.Len(t, orders, 3)
}

func TestStream_SubscribeResponse(t *testing.T) {
	s := newTestStream(t)

	authed := 0
	s.OnAuth(func() { authed++ })

	s.dispatchEvent(parse(t, `{"method":"subscribe","result":{"channel":"balances","snapshot":false},"success":true}`))
	assert.Equal(t, 0, authed)

	s.dispatchEvent(parse(t, `{"method":"subscribe","result":{"channel":"executions","snap_orders":true},"success":true}`))
	assert.Equal(t, 1, authed, "the executions acknowledgement authenticates the stream")
}

func TestStream_Ticker(t *testing.T) {
	s := newTestStream(t)

	var tickers []types.BookTicker
	s.OnBookTickerUpdate(func(bt types.BookTicker) { tickers = append(tickers, bt) })

	s.dispatchEvent(parse(t, `{"channel":"ticker","type":"update","data":[{"symbol":"BTC/USD","bid":100.1,"bid_qty":1.5,"ask":100.2,"ask_qty":2.5,"last":100.1}]}`))
	require.Len(t, tickers, 1)
	assert.Equal(t, types.BookTicker{Symbol: "BTCUSD", Buy: num("100.1"), BuySize: num("1.5"), Sell: num("100.2"), SellSize: num("2.5")}, tickers[0])
}

func TestStream_MarketTrade(t *testing.T) {
	s := newTestStream(t)

	var trades []types.Trade
	s.OnMarketTrade(func(tr types.Trade) { trades = append(trades, tr) })

	s.dispatchEvent(parse(t, `{"channel":"trade","type":"snapshot","data":[{"symbol":"BTC/USD","side":"buy","price":100,"qty":1,"ord_type":"limit","trade_id":1,"timestamp":"2023-09-25T07:48:36.925533Z"}]}`))
	assert.Empty(t, trades, "the snapshot replays old trades")

	s.dispatchEvent(parse(t, `{"channel":"trade","type":"update","data":[{"symbol":"BTC/USD","side":"sell","price":100.5,"qty":2,"ord_type":"market","trade_id":2,"timestamp":"2023-09-25T07:49:37.708706Z"}]}`))
	require.Len(t, trades, 1)
	assert.Equal(t, "BTCUSD", trades[0].Symbol)
	assert.Equal(t, uint64(2), trades[0].ID)
	assert.Equal(t, types.SideTypeSell, trades[0].Side)
	assert.Equal(t, num("201"), trades[0].QuoteQuantity)
}

func TestBookDepth(t *testing.T) {
	assert.Equal(t, 10, bookDepth(types.DepthLevel1))
	assert.Equal(t, 25, bookDepth(types.DepthLevel20))
	assert.Equal(t, 100, bookDepth(types.DepthLevelMedium))
	assert.Equal(t, 500, bookDepth(types.DepthLevel200))
	assert.Equal(t, 1000, bookDepth(types.DepthLevelFull))
	assert.Equal(t, defaultBookDepth, bookDepth(""))
}

// TestStream_PublicIntegration connects to the live public WebSocket. It needs no credentials;
// run it with TEST_KRAKEN_STREAM=1.
func TestStream_PublicIntegration(t *testing.T) {
	if os.Getenv("TEST_KRAKEN_STREAM") != "1" {
		t.Skip("set TEST_KRAKEN_STREAM=1 to run the live public stream test")
	}

	ex, err := New("", "")
	require.NoError(t, err)

	s := ex.NewStream().(*Stream)
	s.SetPublicOnly()
	s.Subscribe(types.BookChannel, "BTCUSD", types.SubscribeOptions{Depth: types.DepthLevel5})
	s.Subscribe(types.KLineChannel, "BTCUSD", types.SubscribeOptions{Interval: types.Interval1m})
	s.Subscribe(types.MarketTradeChannel, "BTCUSD", types.SubscribeOptions{})
	s.Subscribe(types.BookTickerChannel, "ETHUSDT", types.SubscribeOptions{})

	var mu sync.Mutex
	var snapshots, updates, klines, tickers int
	var lastBook types.SliceOrderBook
	s.OnBookSnapshot(func(b types.SliceOrderBook) { mu.Lock(); snapshots++; lastBook = b; mu.Unlock() })
	s.OnBookUpdate(func(b types.SliceOrderBook) { mu.Lock(); updates++; mu.Unlock() })
	s.OnKLine(func(k types.KLine) { mu.Lock(); klines++; mu.Unlock() })
	s.OnBookTickerUpdate(func(bt types.BookTicker) { mu.Lock(); tickers++; mu.Unlock() })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	require.NoError(t, s.Connect(ctx))
	defer s.Close()

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return snapshots > 0 && updates > 0 && klines > 0 && tickers > 0
	}, 25*time.Second, 200*time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, "BTCUSD", lastBook.Symbol)
	assert.Len(t, lastBook.Bids, 10)
	assert.Len(t, lastBook.Asks, 10)

	bid, _ := lastBook.BestBid()
	ask, _ := lastBook.BestAsk()
	assert.True(t, bid.Price.Compare(ask.Price) < 0, "best bid %s should be below best ask %s", bid.Price, ask.Price)
	t.Logf("snapshots=%d updates=%d klines=%d tickers=%d best bid=%s ask=%s", snapshots, updates, klines, tickers, bid.Price, ask.Price)
}
