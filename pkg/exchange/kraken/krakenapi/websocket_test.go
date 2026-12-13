package krakenapi

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// The messages are the examples of the WebSocket v2 reference,
// https://docs.kraken.com/exchange/api-reference/spot-websocket-v2/ticker

func TestParseWebSocketMessage_Control(t *testing.T) {
	e, err := ParseWebSocketMessage([]byte(`{"method":"pong","req_id":101,"time_in":"2023-09-24T14:10:23.799685Z","time_out":"2023-09-24T14:10:23.799703Z"}`))
	require.NoError(t, err)
	assert.IsType(t, &PongEvent{}, e)

	e, err = ParseWebSocketMessage([]byte(`{"channel":"heartbeat"}`))
	require.NoError(t, err)
	assert.IsType(t, &HeartbeatEvent{}, e)

	e, err = ParseWebSocketMessage([]byte(`{"channel":"status","data":[{"api_version":"v2","connection_id":13834774380200032777,"system":"online","version":"2.0.0"}],"type":"update"}`))
	require.NoError(t, err)
	status, ok := e.(*StatusEvent)
	require.True(t, ok)
	assert.Equal(t, "online", status.Data[0].System)
	assert.Equal(t, uint64(13834774380200032777), status.Data[0].ConnectionID)

	e, err = ParseWebSocketMessage([]byte(`{"channel":"something_new","data":[]}`))
	require.NoError(t, err)
	assert.Nil(t, e)

	_, err = ParseWebSocketMessage([]byte(`not json`))
	assert.Error(t, err)
}

func TestParseWebSocketMessage_SubscribeResponse(t *testing.T) {
	e, err := ParseWebSocketMessage([]byte(`{
		"method": "subscribe",
		"result": {"channel": "ohlc", "interval": 5, "snapshot": true, "symbol": "ALGO/USD", "warnings": ["timestamp is deprecated, use interval_begin"]},
		"success": true,
		"time_in": "2023-10-04T16:26:01.802708Z",
		"time_out": "2023-10-04T16:26:01.802791Z"
	}`))
	require.NoError(t, err)

	resp, ok := e.(*WebSocketResponse)
	require.True(t, ok)
	assert.True(t, resp.Success)

	result, err := resp.ParseResult()
	require.NoError(t, err)
	assert.Equal(t, "ohlc", result.Channel)
	assert.Equal(t, "ALGO/USD", result.Symbol)
	assert.Equal(t, []string{"timestamp is deprecated, use interval_begin"}, result.Warnings)

	e, err = ParseWebSocketMessage([]byte(`{"method":"subscribe","error":"Token is expired","success":false,"result":{"channel":"executions"}}`))
	require.NoError(t, err)
	resp = e.(*WebSocketResponse)
	assert.False(t, resp.Success)
	assert.Equal(t, "Token is expired", resp.Error)
}

func TestParseWebSocketMessage_Book(t *testing.T) {
	e, err := ParseWebSocketMessage([]byte(`{
		"channel": "book",
		"type": "update",
		"data": [{
			"symbol": "MATIC/USD",
			"bids": [{"price": 0.5657, "qty": 1098.3947558}],
			"asks": [],
			"checksum": 2114181697,
			"timestamp": "2023-10-06T17:35:55.440295Z"
		}]
	}`))
	require.NoError(t, err)

	book, ok := e.(*BookEvent)
	require.True(t, ok)
	assert.Equal(t, MessageTypeUpdate, book.Type)
	require.Len(t, book.Data, 1)
	assert.Equal(t, "MATIC/USD", book.Data[0].Symbol)
	assert.Equal(t, fixedpoint.MustNewFromString("0.5657"), book.Data[0].Bids[0].Price)
	assert.Equal(t, fixedpoint.MustNewFromString("1098.3947558"), book.Data[0].Bids[0].Qty)
	assert.Empty(t, book.Data[0].Asks)
	assert.Equal(t, uint32(2114181697), book.Data[0].Checksum)
	assert.Equal(t, time.Date(2023, 10, 6, 17, 35, 55, 440295000, time.UTC), book.Data[0].Timestamp)
}

func TestParseWebSocketMessage_Ticker(t *testing.T) {
	e, err := ParseWebSocketMessage([]byte(`{
		"channel": "ticker",
		"type": "snapshot",
		"data": [{
			"symbol": "ALGO/USD", "bid": 0.10025, "bid_qty": 740.0, "ask": 0.10036, "ask_qty": 1361.44813783,
			"last": 0.10035, "volume": 997038.98383185, "vwap": 0.10148, "trades": 4821, "low": 0.09979,
			"high": 0.10285, "change": -0.00017, "change_pct": -0.17, "timestamp": "2023-09-25T09:04:31.742648Z"
		}]
	}`))
	require.NoError(t, err)

	ticker := e.(*TickerEvent)
	assert.Equal(t, fixedpoint.MustNewFromString("0.10025"), ticker.Data[0].Bid)
	assert.Equal(t, fixedpoint.MustNewFromString("740"), ticker.Data[0].BidQty)
	assert.Equal(t, fixedpoint.MustNewFromString("-0.00017"), ticker.Data[0].Change)
}

func TestParseWebSocketMessage_Trade(t *testing.T) {
	e, err := ParseWebSocketMessage([]byte(`{
		"channel": "trade",
		"type": "update",
		"data": [{"symbol": "MATIC/USD", "side": "sell", "price": 0.5117, "qty": 40.0, "ord_type": "market", "trade_id": 4665906, "timestamp": "2023-09-25T07:49:37.708706Z"}]
	}`))
	require.NoError(t, err)

	trade := e.(*TradeEvent)
	assert.Equal(t, SideSell, trade.Data[0].Side)
	assert.Equal(t, OrderTypeMarket, trade.Data[0].OrderType)
	assert.Equal(t, uint64(4665906), trade.Data[0].TradeID)
}

func TestParseWebSocketMessage_OHLC(t *testing.T) {
	e, err := ParseWebSocketMessage([]byte(`{
		"channel": "ohlc",
		"type": "snapshot",
		"timestamp": "2023-10-04T16:26:01.806315597Z",
		"data": [{
			"symbol": "ALGO/USD", "open": 0.09875, "high": 0.0988, "low": 0.09875, "close": 0.09875, "trades": 13,
			"volume": 16255.46368, "vwap": 0.09879, "interval_begin": "2023-10-04T15:30:00.000000000Z", "interval": 5,
			"timestamp": "2023-10-04T15:35:00.000000Z"
		}]
	}`))
	require.NoError(t, err)

	ohlc := e.(*OHLCEvent)
	require.Len(t, ohlc.Data, 1)
	assert.Equal(t, time.Date(2023, 10, 4, 15, 30, 0, 0, time.UTC), ohlc.Data[0].IntervalBegin)
	assert.Equal(t, 5, ohlc.Data[0].Interval)
	assert.Equal(t, int64(13), ohlc.Data[0].Trades)
}

func TestParseWebSocketMessage_Executions(t *testing.T) {
	e, err := ParseWebSocketMessage([]byte(`{
		"channel": "executions",
		"type": "update",
		"data": [{
			"order_id": "OK4GJX-KSTLS-7DZZO5", "order_userref": 3, "exec_id": "TGBB7L-HT5LX-J3BZ4A", "exec_type": "trade",
			"trade_id": 62887576, "symbol": "BTC/USD", "side": "sell", "last_qty": 0.005, "last_price": 26599.9,
			"liquidity_ind": "t", "cost": 132.9995, "order_type": "limit", "timestamp": "2023-09-22T10:33:05.709993Z",
			"order_status": "partially_filled", "cum_qty": 0.005, "cum_cost": 132.9995, "avg_price": 26599.9,
			"fee_usd_equiv": 0.3458, "fees": [{"asset": "USD", "qty": 0.3458}]
		}],
		"sequence": 10
	}`))
	require.NoError(t, err)

	ev := e.(*ExecutionsEvent)
	assert.Equal(t, int64(10), ev.Sequence)
	r := ev.Data[0]
	assert.Equal(t, ExecTypeTrade, r.ExecType)
	assert.Equal(t, ExecOrderStatusPartiallyFilled, r.OrderStatus)
	assert.Equal(t, uint64(62887576), r.TradeID)
	assert.Equal(t, fixedpoint.MustNewFromString("26599.9"), r.LastPrice)
	require.NotNil(t, r.CumQty)
	assert.Equal(t, fixedpoint.MustNewFromString("0.005"), *r.CumQty)
	assert.Nil(t, r.OrderQty, "absent fields stay nil")
	assert.Equal(t, []Fee{{Asset: "USD", Qty: fixedpoint.MustNewFromString("0.3458")}}, r.Fees)
}

func TestExecutionReport_Merge(t *testing.T) {
	var pending, live ExecutionReport
	require.NoError(t, json.Unmarshal([]byte(`{
		"order_id": "OK4GJX-KSTLS-7DZZO5", "order_userref": 3, "symbol": "BTC/USD", "order_qty": 0.005, "cum_cost": 0.0,
		"time_in_force": "GTC", "exec_type": "pending_new", "side": "sell", "order_type": "limit",
		"limit_price": 26500.0, "order_status": "pending_new", "timestamp": "2023-09-22T10:33:05.709950Z"
	}`), &pending))
	require.NoError(t, json.Unmarshal([]byte(`{
		"timestamp": "2023-09-22T10:33:05.709982Z", "order_status": "new", "exec_type": "new", "order_userref": 3,
		"order_id": "OK4GJX-KSTLS-7DZZO5"
	}`), &live))

	state := pending
	state.Merge(live)

	assert.Equal(t, ExecOrderStatusNew, state.OrderStatus)
	assert.Equal(t, ExecTypeNew, state.ExecType)
	assert.Equal(t, time.Date(2023, 9, 22, 10, 33, 5, 709982000, time.UTC), state.Timestamp)

	// the fields the "new" event does not carry are kept
	assert.Equal(t, "BTC/USD", state.Symbol)
	assert.Equal(t, SideSell, state.Side)
	assert.Equal(t, OrderTypeLimit, state.OrderType)
	require.NotNil(t, state.LimitPrice)
	assert.Equal(t, fixedpoint.MustNewFromString("26500"), *state.LimitPrice)
	require.NotNil(t, state.OrderQty)
	assert.Equal(t, fixedpoint.MustNewFromString("0.005"), *state.OrderQty)
}

func TestWebSocketRequest_StringRedactsToken(t *testing.T) {
	req := WebSocketRequest{
		Method: MethodSubscribe,
		Params: &SubscribeParams{Channel: ChannelExecutions, Token: "G38a1tGFzqGiUCmnegBcm8d4nfP3tytiNQz6tkCBYXY"},
	}

	assert.NotContains(t, req.String(), "G38a1tGFzqGiUCmnegBcm8d4nfP3tytiNQz6tkCBYXY")
	assert.Contains(t, req.String(), "<redacted>")
	assert.Equal(t, "G38a1tGFzqGiUCmnegBcm8d4nfP3tytiNQz6tkCBYXY", req.Params.Token, "the request itself is not modified")

	data, err := json.Marshal(req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"method":"subscribe","params":{"channel":"executions","token":"G38a1tGFzqGiUCmnegBcm8d4nfP3tytiNQz6tkCBYXY"}}`, string(data))
}
