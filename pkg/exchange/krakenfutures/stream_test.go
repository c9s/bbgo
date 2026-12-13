package krakenfutures

import (
	"context"
	"encoding/json"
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
	require.NoError(t, ex.ensureSymbols(context.Background()))
	return NewStream(ex)
}

// feed parses a frame as the stream does and dispatches it.
func feed(t *testing.T, s *Stream, frame string) {
	t.Helper()

	e, err := parseWebSocketMessage([]byte(frame))
	require.NoError(t, err)
	s.dispatchEvent(e)
}

func TestStream_BuildPublicSubscriptions(t *testing.T) {
	s := newTestStream(t)

	requests, depths := s.buildPublicSubscriptions([]types.Subscription{
		{Symbol: "BTCUSD", Channel: types.BookChannel, Options: types.SubscribeOptions{Depth: types.DepthLevel5}},
		{Symbol: "ETHUSD", Channel: types.BookChannel, Options: types.SubscribeOptions{Depth: types.DepthLevel5}},
		{Symbol: "BTCUSD", Channel: types.MarketTradeChannel},
		{Symbol: "BTCUSD", Channel: types.BookTickerChannel},
		{Symbol: "BTCUSD", Channel: types.KLineChannel, Options: types.SubscribeOptions{Interval: types.Interval1h}},
		{Symbol: "BTCUSD", Channel: types.KLineChannel, Options: types.SubscribeOptions{Interval: types.Interval12h}},
		{Symbol: "DOGEUSDT", Channel: types.BookChannel},
	})

	data, err := json.Marshal(requests)
	require.NoError(t, err)
	assert.JSONEq(t, `[
		{"method":"subscribe","params":{"channel":"book","asset_class":"derivatives","symbol":["PF_ETHUSD","PF_XBTUSD"],"depth":10}},
		{"method":"subscribe","params":{"channel":"ohlc","asset_class":"derivatives","symbol":["PF_XBTUSD"],"interval":60}},
		{"method":"subscribe","params":{"channel":"ticker","asset_class":"derivatives","symbol":["PF_XBTUSD"]}},
		{"method":"subscribe","params":{"channel":"trade","asset_class":"derivatives","symbol":["PF_XBTUSD"]}}
	]`, string(data), "12h has no websocket klines, an unknown symbol is skipped")
	assert.Equal(t, map[string]int{"PF_XBTUSD": 10, "PF_ETHUSD": 10}, depths)
}

func TestStream_PrivateSubscriptions(t *testing.T) {
	data, err := json.Marshal(privateSubscriptions("tok"))
	require.NoError(t, err)
	assert.JSONEq(t, `[
		{"method":"subscribe","params":{"channel":"executions","asset_class":"derivatives","token":"tok","snap_orders":true,"snap_trades":false}},
		{"method":"subscribe","params":{"channel":"positions","asset_class":"derivatives","token":"tok","with_margin":true}},
		{"method":"subscribe","params":{"channel":"balances","token":"tok","snapshot":false}}
	]`, string(data), "balances is account wide and takes no asset_class")

	for _, req := range privateSubscriptions("secret-token") {
		assert.NotContains(t, req.String(), "secret-token")
	}
}

// the frames below are live captures of uws.kraken.com/v2/public, trimmed
const (
	bookSnapshotFrame = `{"channel":"book","type":"snapshot","data":[{"symbol":"PF_XBTUSD","bids":[{"price":47904,"qty":0.0360},{"price":47903,"qty":0.0933}],"asks":[{"price":47905,"qty":0.1208},{"price":47907,"qty":0.0528}],"checksum":406365408,"timestamp":"2026-12-13T20:03:59.167Z"}]}`
	bookUpdateFrame   = `{"channel":"book","type":"update","data":[{"symbol":"PF_XBTUSD","checksum":2866641389,"timestamp":"2026-12-13T20:03:59.301261557Z","bids":[{"price":47904.5,"qty":0.4596}],"asks":[]}]}`
	tickerFrame       = `{"channel":"ticker","type":"update","data":[{"symbol":"PF_XBTUSD","timestamp":"2026-12-13T20:04:00.003011058Z","volume":5575.1000,"bid":47904,"ask":47905,"last":47908,"low":47365,"high":48717,"open":47763,"mark":47907.03888741073,"bid_qty":0.1772,"ask_qty":0.0680,"funding_rate":-0.017257616938640981}]}`
	tradeFrame        = `{"channel":"trade","type":"update","data":[{"symbol":"PF_XBTUSD","side":"sell","price":47905,"qty":0.0316,"ord_type":"limit","trade_id":116893424,"timestamp":"2026-12-13T20:04:02.961649565Z"}]}`
	ohlcSnapshotFrame = `{"channel":"ohlc","type":"snapshot","timestamp":"2026-12-13T20:03:59.167734296Z","data":[{"symbol":"PF_XBTUSD","tick_type":"trade","open":47915,"high":47932,"low":47915,"close":47932,"trades":33,"volume":1.0329,"vwap":47927.02546229063,"interval_begin":"2026-12-13T19:53:00.000000000Z","interval":1,"timestamp":"2026-12-13T19:54:00.000000Z"},{"symbol":"PF_XBTUSD","tick_type":"trade","open":47931,"high":47948,"low":47931,"close":47945,"trades":59,"volume":1.1510,"vwap":47939.02623805386,"interval_begin":"2026-12-13T20:03:00.000000000Z","interval":1,"timestamp":"2026-12-13T20:04:00.000000Z"}]}`
	ohlcUpdateFrame   = `{"channel":"ohlc","type":"update","timestamp":"2026-12-13T20:04:03.499312319Z","data":[{"symbol":"PF_XBTUSD","tick_type":"trade","open":47905,"high":47905,"low":47905,"close":47905,"trades":1,"volume":0.0316,"vwap":47905.00000000000,"interval_begin":"2026-12-13T20:04:00.000000000Z","interval":1,"timestamp":"2026-12-13T20:05:00.000000Z"}]}`
)

func TestStream_Book(t *testing.T) {
	s := newTestStream(t)
	s.bookDepths = map[string]int{"PF_XBTUSD": 2}

	var snapshots, updates []types.SliceOrderBook
	s.OnBookSnapshot(func(b types.SliceOrderBook) { snapshots = append(snapshots, b) })
	s.OnBookUpdate(func(b types.SliceOrderBook) { updates = append(updates, b) })

	feed(t, s, bookUpdateFrame) // before the snapshot: dropped
	feed(t, s, bookSnapshotFrame)
	feed(t, s, bookUpdateFrame)

	require.Len(t, snapshots, 1)
	assert.Equal(t, "BTCUSD", snapshots[0].Symbol)
	assert.Equal(t, num("47904"), snapshots[0].Bids[0].Price)
	assert.Equal(t, num("47905"), snapshots[0].Asks[0].Price)

	// the new best bid pushes 47903 out of the depth of 2: emitted as a removal
	require.Len(t, updates, 1)
	assert.Equal(t, types.PriceVolumeSlice{
		{Price: num("47904.5"), Volume: num("0.4596")},
		{Price: num("47903")},
	}, updates[0].Bids)
}

func TestStream_TickerTradeKLine(t *testing.T) {
	s := newTestStream(t)

	var tickers []types.BookTicker
	var trades []types.Trade
	var klines, closed []types.KLine
	s.OnBookTickerUpdate(func(b types.BookTicker) { tickers = append(tickers, b) })
	s.OnMarketTrade(func(tr types.Trade) { trades = append(trades, tr) })
	s.OnKLine(func(k types.KLine) { klines = append(klines, k) })
	s.OnKLineClosed(func(k types.KLine) { closed = append(closed, k) })

	feed(t, s, tickerFrame)
	require.Len(t, tickers, 1)
	assert.Equal(t, types.BookTicker{Symbol: "BTCUSD", Buy: num("47904"), BuySize: num("0.1772"), Sell: num("47905"), SellSize: num("0.068")}, tickers[0])

	feed(t, s, tradeFrame)
	require.Len(t, trades, 1)
	assert.Equal(t, uint64(116893424), trades[0].ID)
	assert.Equal(t, types.SideTypeSell, trades[0].Side)
	assert.Equal(t, num("0.0316"), trades[0].Quantity)
	assert.True(t, trades[0].IsFutures)

	feed(t, s, ohlcSnapshotFrame)
	require.Len(t, klines, 1, "the snapshot seeds the newest candle only")
	assert.Equal(t, types.Interval1m, klines[0].Interval)
	assert.False(t, klines[0].Closed)

	feed(t, s, ohlcUpdateFrame)
	require.Len(t, closed, 1, "the next interval closes the open candle")
	assert.Equal(t, num("47945"), closed[0].Close)
	assert.True(t, closed[0].Closed)
	assert.Equal(t, num("47905"), klines[len(klines)-1].Open)
}

// the executions frames follow the documented derivatives lifecycle: new, then trades that end
// with order_status filled, without a filled exec_type
const (
	execSnapshotFrame = `{"channel":"executions","type":"snapshot","sequence":1,"data":[{"order_id":"5d1c4a32-7f43-4fd4-8f3f-6ab4d1a3c9e0","cl_ord_id":"bbgo-1","exec_type":"new","order_status":"new","symbol":"PF_XBTUSD","side":"buy","order_type":"limit","order_qty":0.002,"limit_price":47000,"post_only":true,"reduce_only":false,"cum_qty":0,"timestamp":"2026-12-13T20:10:00.000Z"}]}`
	execTrade1Frame   = `{"channel":"executions","type":"update","sequence":2,"data":[{"order_id":"5d1c4a32-7f43-4fd4-8f3f-6ab4d1a3c9e0","exec_type":"trade","order_status":"partially_filled","exec_id":"a1b2c3d4-0000-4000-8000-000000000001","trade_id":2001,"last_qty":0.001,"last_price":47000,"cost":47,"liquidity_ind":"m","fees":[{"asset":"USD","qty":0.0094}],"cum_qty":0.001,"avg_price":47000,"timestamp":"2026-12-13T20:11:00.000Z"}]}`
	execTrade2Frame   = `{"channel":"executions","type":"update","sequence":3,"data":[{"order_id":"5d1c4a32-7f43-4fd4-8f3f-6ab4d1a3c9e0","exec_type":"trade","order_status":"filled","exec_id":"a1b2c3d4-0000-4000-8000-000000000002","trade_id":2002,"last_qty":0.001,"last_price":47000,"cost":47,"liquidity_ind":"m","fees":[{"asset":"USD","qty":0.0094}],"cum_qty":0.002,"avg_price":47000,"timestamp":"2026-12-13T20:12:00.000Z"}]}`
)

func TestStream_Executions(t *testing.T) {
	s := newTestStream(t)

	var events []string
	var orders []types.Order
	var trades []types.Trade
	s.OnOrderUpdate(func(o types.Order) {
		events = append(events, "order:"+string(o.Status))
		orders = append(orders, o)
	})
	s.OnTradeUpdate(func(tr types.Trade) {
		events = append(events, "trade")
		trades = append(trades, tr)
	})

	feed(t, s, execSnapshotFrame)
	feed(t, s, execTrade1Frame)
	feed(t, s, execTrade2Frame)

	assert.Equal(t, []string{"order:NEW", "trade", "order:PARTIALLY_FILLED", "trade", "order:FILLED"}, events)

	o := orders[0]
	assert.Equal(t, "BTCUSD", o.Symbol)
	assert.Equal(t, "bbgo-1", o.ClientOrderID)
	assert.Equal(t, types.OrderTypeLimitMaker, o.Type)
	assert.Equal(t, num("0.002"), o.Quantity)
	assert.Equal(t, num("47000"), o.Price)
	assert.True(t, o.IsWorking)
	assert.True(t, o.IsFutures)

	last := orders[len(orders)-1]
	assert.Equal(t, num("0.002"), last.ExecutedQuantity)
	assert.Equal(t, types.OrderTypeLimitMaker, last.Type, "merged from the first report")
	assert.False(t, last.IsWorking)

	tr := trades[0]
	assert.Equal(t, hashStringID("a1b2c3d4-0000-4000-8000-000000000001"), tr.ID, "the exec_id, as in the history api")
	assert.Equal(t, "5d1c4a32-7f43-4fd4-8f3f-6ab4d1a3c9e0", tr.OrderUUID)
	assert.Equal(t, types.SideTypeBuy, tr.Side)
	assert.True(t, tr.IsMaker)
	assert.Equal(t, num("47"), tr.QuoteQuantity)
	assert.Equal(t, num("0.0094"), tr.Fee)
	assert.Equal(t, "USD", tr.FeeCurrency)

	assert.Empty(t, s.orders, "a filled order is forgotten")
}

// the positions frame is the documented example, without the type, which the live channel does
// not send
const positionsFrame = `{"channel":"positions","data":{"time":"2023-10-16T13:18:35.318297123Z","futures":[{"tradeable":"PF_XBTUSD","size":0.04,"entry_price":26911.75,"mark_price":29900.81124638736,"index_price":29900.47,"fill_time":"2023-10-16T09:12:44.104512000Z","pnl":119.56244985549435,"initial_margin":21.529400000000003,"maintenance_margin":10.764700000000001,"liquidation_threshold":9572.804662403718,"max_fixed_leverage":50,"pnl_currency":"USD"},{"tradeable":"PF_ETHUSD","size":-1.5,"entry_price":1612.4,"mark_price":1598.0535,"fill_time":"2023-10-16T09:40:12.551200000Z","pnl":21.52,"pnl_currency":"USD"}]}}`

func TestStream_Positions(t *testing.T) {
	s := newTestStream(t)

	var snapshots, updates []types.FuturesPositionMap
	s.OnFuturesPositionSnapshot(func(m types.FuturesPositionMap) { snapshots = append(snapshots, m) })
	s.OnFuturesPositionUpdate(func(m types.FuturesPositionMap) { updates = append(updates, m) })

	feed(t, s, positionsFrame)
	require.Len(t, snapshots, 1)
	assert.Empty(t, updates)

	m := snapshots[0]
	require.Len(t, m, 2)

	btc := m[types.NewPositionKey("BTCUSD", types.PositionLong)]
	assert.Equal(t, num("0.04"), btc.Base)
	assert.Equal(t, num("26911.75"), btc.AverageCost)
	assert.Equal(t, "BTC", btc.BaseCurrency)
	assert.True(t, btc.Isolated, "a max fixed leverage is an isolated position")
	assert.Equal(t, num("9572.804662403718").Round(4, 0), btc.PositionRisk.LiquidationPrice.Round(4, 0))

	eth := m[types.NewPositionKey("ETHUSD", types.PositionShort)]
	assert.Equal(t, num("-1.5"), eth.Base)
	assert.Equal(t, types.PositionShort, eth.PositionSide)
	assert.False(t, eth.Isolated)

	feed(t, s, `{"channel":"positions","data":{"time":"2023-10-16T13:19:00Z","futures":[],"options":[]}}`)
	require.Len(t, updates, 1)
	assert.Empty(t, updates[0], "every message carries all the positions: none left")

	feed(t, s, `{"channel":"positions","error":"snapshot_too_large","data":{"futures":[],"options":[]}}`)
	assert.Len(t, updates, 1, "an error message is not a position update")

	s.resetState()
	feed(t, s, positionsFrame)
	assert.Len(t, snapshots, 2, "a new connection starts with a snapshot")
}

func TestStream_HandleResponse(t *testing.T) {
	s := newTestStream(t)

	authed := 0
	s.OnAuth(func() { authed++ })

	feed(t, s, `{"method":"subscribe","req_id":1,"result":{"channel":"positions","with_margin":true},"success":true,"time_in":"2026-12-13T20:03:59.167475Z","time_out":"2026-12-13T20:03:59.167583Z"}`)
	assert.Equal(t, 0, authed)

	feed(t, s, `{"method":"subscribe","result":{"channel":"executions"},"success":true,"time_in":"2026-12-13T20:03:59.167475Z","time_out":"2026-12-13T20:03:59.167583Z"}`)
	assert.Equal(t, 1, authed, "the executions acknowledgement authenticates the stream")
}

func TestStream_CloseDueCandles(t *testing.T) {
	s := newTestStream(t)

	var closed []types.KLine
	s.OnKLineClosed(func(k types.KLine) { closed = append(closed, k) })

	feed(t, s, ohlcUpdateFrame)
	begin := time.Date(2026, 12, 13, 20, 4, 0, 0, time.UTC)

	s.closeDueCandles(begin.Add(time.Minute))
	assert.Empty(t, closed, "within the grace period")

	s.closeDueCandles(begin.Add(time.Minute + candleCloseGrace))
	require.Len(t, closed, 1)

	s.closeDueCandles(begin.Add(2 * time.Minute))
	assert.Len(t, closed, 1, "closed once")
}

func TestParseWebSocketMessage_Heartbeat(t *testing.T) {
	e, err := parseWebSocketMessage([]byte(`{"channel":"heartbeat"}`))
	require.NoError(t, err)
	assert.IsType(t, &types.WebsocketPongEvent{}, e)

	e, err = parseWebSocketMessage([]byte(`{"channel":"positions","type":"update","data":{"futures":[]}}`))
	require.NoError(t, err)
	assert.IsType(t, &krakenapi.PositionsEvent{}, e)
}
