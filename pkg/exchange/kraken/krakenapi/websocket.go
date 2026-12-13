package krakenapi

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// WebSocket v2 channels.
// See https://docs.kraken.com/exchange/api-reference/spot-websocket-v2/ticker
const (
	ChannelBook       = "book"
	ChannelTicker     = "ticker"
	ChannelTrade      = "trade"
	ChannelOHLC       = "ohlc"
	ChannelExecutions = "executions"
	ChannelBalances   = "balances"
	ChannelHeartbeat  = "heartbeat"
	ChannelStatus     = "status"
)

// WebSocket v2 methods.
const (
	MethodSubscribe   = "subscribe"
	MethodUnsubscribe = "unsubscribe"
	MethodPing        = "ping"
	MethodPong        = "pong"
)

// The message types of the channel data.
const (
	MessageTypeSnapshot = "snapshot"
	MessageTypeUpdate   = "update"
)

// BookDepths are the depths the book channel accepts.
var BookDepths = []int{10, 25, 100, 500, 1000}

// WebSocketRequest is a request frame, e.g. a subscription:
//
//	{"method": "subscribe", "params": {"channel": "book", "symbol": ["BTC/USD"], "depth": 100}}
type WebSocketRequest struct {
	Method string           `json:"method"`
	Params *SubscribeParams `json:"params,omitempty"`
	ReqID  int64            `json:"req_id,omitempty"`
}

// String omits the token, which authenticates the private channels of the connection.
func (r WebSocketRequest) String() string {
	if r.Params == nil {
		return fmt.Sprintf("WebSocketRequest{Method: %s, ReqID: %d}", r.Method, r.ReqID)
	}

	p := *r.Params
	if p.Token != "" {
		p.Token = "<redacted>"
	}

	return fmt.Sprintf("WebSocketRequest{Method: %s, ReqID: %d, Params: %+v}", r.Method, r.ReqID, p)
}

type SubscribeParams struct {
	Channel string   `json:"channel"`
	Symbol  []string `json:"symbol,omitempty"`

	// Depth is the book depth, one of BookDepths.
	Depth int `json:"depth,omitempty"`

	// Interval is the ohlc interval in minutes.
	Interval int `json:"interval,omitempty"`

	Snapshot *bool `json:"snapshot,omitempty"`

	// Token authenticates the private channels.
	Token string `json:"token,omitempty"`

	// SnapOrders and SnapTrades select the content of the executions snapshot.
	SnapOrders *bool `json:"snap_orders,omitempty"`
	SnapTrades *bool `json:"snap_trades,omitempty"`
}

// WebSocketResponse is the acknowledgement of a request, e.g. of a subscription. A subscription
// to several symbols is acknowledged once per symbol.
type WebSocketResponse struct {
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	ReqID   int64           `json:"req_id"`
	TimeIn  time.Time       `json:"time_in"`
	TimeOut time.Time       `json:"time_out"`
}

// SubscriptionResult is the result of a subscribe or unsubscribe acknowledgement.
type SubscriptionResult struct {
	Channel  string   `json:"channel"`
	Symbol   string   `json:"symbol"`
	Warnings []string `json:"warnings"`
}

// ParseResult decodes the result of a subscribe or unsubscribe acknowledgement.
func (r *WebSocketResponse) ParseResult() (SubscriptionResult, error) {
	var result SubscriptionResult
	if len(r.Result) == 0 {
		return result, nil
	}

	err := json.Unmarshal(r.Result, &result)
	return result, err
}

// PongEvent is the response to a ping request.
type PongEvent struct{}

// HeartbeatEvent is sent about once per second when there is no other traffic.
type HeartbeatEvent struct{}

// StatusEvent is sent on connect and when the system status changes.
type StatusEvent struct {
	Data []struct {
		APIVersion   string `json:"api_version"`
		ConnectionID uint64 `json:"connection_id"`

		// System is one of online, maintenance, cancel_only, post_only.
		System  string `json:"system"`
		Version string `json:"version"`
	} `json:"data"`
}

type BookLevel struct {
	Price fixedpoint.Value `json:"price"`
	Qty   fixedpoint.Value `json:"qty"`
}

type BookData struct {
	Symbol    string      `json:"symbol"`
	Bids      []BookLevel `json:"bids"`
	Asks      []BookLevel `json:"asks"`
	Checksum  uint32      `json:"checksum"`
	Timestamp time.Time   `json:"timestamp"`
}

// BookEvent is a level 2 book snapshot or update. A level with a zero quantity is removed.
// Levels pushed out of the subscribed depth are not removed explicitly: the client has to
// truncate its book to the depth after each update.
type BookEvent struct {
	Type string     `json:"type"`
	Data []BookData `json:"data"`
}

type TickerData struct {
	Symbol    string           `json:"symbol"`
	Bid       fixedpoint.Value `json:"bid"`
	BidQty    fixedpoint.Value `json:"bid_qty"`
	Ask       fixedpoint.Value `json:"ask"`
	AskQty    fixedpoint.Value `json:"ask_qty"`
	Last      fixedpoint.Value `json:"last"`
	Volume    fixedpoint.Value `json:"volume"`
	VWAP      fixedpoint.Value `json:"vwap"`
	Low       fixedpoint.Value `json:"low"`
	High      fixedpoint.Value `json:"high"`
	Change    fixedpoint.Value `json:"change"`
	ChangePct fixedpoint.Value `json:"change_pct"`
	Timestamp time.Time        `json:"timestamp"`
}

type TickerEvent struct {
	Type string       `json:"type"`
	Data []TickerData `json:"data"`
}

type TradeData struct {
	Symbol    string           `json:"symbol"`
	Side      Side             `json:"side"`
	Price     fixedpoint.Value `json:"price"`
	Qty       fixedpoint.Value `json:"qty"`
	OrderType OrderType        `json:"ord_type"`
	TradeID   uint64           `json:"trade_id"`
	Timestamp time.Time        `json:"timestamp"`
}

type TradeEvent struct {
	Type string      `json:"type"`
	Data []TradeData `json:"data"`
}

type OHLCData struct {
	Symbol string           `json:"symbol"`
	Open   fixedpoint.Value `json:"open"`
	High   fixedpoint.Value `json:"high"`
	Low    fixedpoint.Value `json:"low"`
	Close  fixedpoint.Value `json:"close"`
	Trades int64            `json:"trades"`
	Volume fixedpoint.Value `json:"volume"`
	VWAP   fixedpoint.Value `json:"vwap"`

	// IntervalBegin is the start time of the candle.
	IntervalBegin time.Time `json:"interval_begin"`

	// Interval is in minutes.
	Interval int `json:"interval"`
}

// OHLCEvent carries candles. The snapshot holds the recent candles; each update is the current
// state of the candle that is still open, so a candle is closed once an update for the next
// interval arrives.
type OHLCEvent struct {
	Type string     `json:"type"`
	Data []OHLCData `json:"data"`
}

type Fee struct {
	Asset string           `json:"asset"`
	Qty   fixedpoint.Value `json:"qty"`
}

// The exec_type values of an execution report.
const (
	ExecTypePendingNew    = "pending_new"
	ExecTypeNew           = "new"
	ExecTypeTrade         = "trade"
	ExecTypeFilled        = "filled"
	ExecTypeIcebergRefill = "iceberg_refill"
	ExecTypeCanceled      = "canceled"
	ExecTypeExpired       = "expired"
	ExecTypeAmended       = "amended"
	ExecTypeRestated      = "restated"
	ExecTypeStatus        = "status"
)

// The order_status values of an execution report.
const (
	ExecOrderStatusPendingNew      = "pending_new"
	ExecOrderStatusNew             = "new"
	ExecOrderStatusPartiallyFilled = "partially_filled"
	ExecOrderStatusFilled          = "filled"
	ExecOrderStatusCanceled        = "canceled"
	ExecOrderStatusExpired         = "expired"
)

// ExecutionReport is an order event or a fill of the executions channel.
//
// The fields present depend on exec_type: a "new" event can carry nothing but the order id and
// the status. The fields that are not always present and that a later event can change are
// pointers, so that the stream can merge the reports of an order into its full state.
type ExecutionReport struct {
	OrderID       string `json:"order_id"`
	ClientOrderID string `json:"cl_ord_id"`
	OrderUserRef  *int64 `json:"order_userref"`

	ExecType    string `json:"exec_type"`
	OrderStatus string `json:"order_status"`

	Symbol      string    `json:"symbol"`
	Side        Side      `json:"side"`
	OrderType   OrderType `json:"order_type"`
	TimeInForce string    `json:"time_in_force"`
	PostOnly    *bool     `json:"post_only"`

	OrderQty   *fixedpoint.Value `json:"order_qty"`
	LimitPrice *fixedpoint.Value `json:"limit_price"`
	StopPrice  *fixedpoint.Value `json:"stop_price"`

	CumQty   *fixedpoint.Value `json:"cum_qty"`
	CumCost  *fixedpoint.Value `json:"cum_cost"`
	AvgPrice *fixedpoint.Value `json:"avg_price"`

	// trade events only
	ExecID       string           `json:"exec_id"`
	TradeID      uint64           `json:"trade_id"`
	LastQty      fixedpoint.Value `json:"last_qty"`
	LastPrice    fixedpoint.Value `json:"last_price"`
	Cost         fixedpoint.Value `json:"cost"`
	LiquidityInd string           `json:"liquidity_ind"`
	Fees         []Fee            `json:"fees"`

	FeeCurrencyPreference string `json:"fee_ccy_pref"`

	Reason    string    `json:"reason"`
	Timestamp time.Time `json:"timestamp"`
}

// Merge updates the report with the fields present in a later report of the same order.
func (r *ExecutionReport) Merge(o ExecutionReport) {
	setString := func(dst *string, src string) {
		if src != "" {
			*dst = src
		}
	}

	setString(&r.ClientOrderID, o.ClientOrderID)
	setString(&r.ExecType, o.ExecType)
	setString(&r.OrderStatus, o.OrderStatus)
	setString(&r.Symbol, o.Symbol)
	setString((*string)(&r.Side), string(o.Side))
	setString((*string)(&r.OrderType), string(o.OrderType))
	setString(&r.TimeInForce, o.TimeInForce)
	setString(&r.Reason, o.Reason)

	if o.OrderUserRef != nil {
		r.OrderUserRef = o.OrderUserRef
	}

	if o.PostOnly != nil {
		r.PostOnly = o.PostOnly
	}

	for _, f := range []struct{ dst, src **fixedpoint.Value }{
		{&r.OrderQty, &o.OrderQty},
		{&r.LimitPrice, &o.LimitPrice},
		{&r.StopPrice, &o.StopPrice},
		{&r.CumQty, &o.CumQty},
		{&r.CumCost, &o.CumCost},
		{&r.AvgPrice, &o.AvgPrice},
	} {
		if *f.src != nil {
			*f.dst = *f.src
		}
	}

	if !o.Timestamp.IsZero() {
		r.Timestamp = o.Timestamp
	}
}

type ExecutionsEvent struct {
	Type     string            `json:"type"`
	Data     []ExecutionReport `json:"data"`
	Sequence int64             `json:"sequence"`
}

// BalanceData is an entry of the balances channel: a balance in the snapshot, a ledger entry
// in the updates. The balance is the total, the amount held by open orders is not reported.
type BalanceData struct {
	Asset      string           `json:"asset"`
	AssetClass string           `json:"asset_class"`
	Balance    fixedpoint.Value `json:"balance"`

	// update only
	LedgerID   string           `json:"ledger_id"`
	Type       string           `json:"type"`
	WalletType string           `json:"wallet_type"`
	Amount     fixedpoint.Value `json:"amount"`
	Fee        fixedpoint.Value `json:"fee"`
	Timestamp  time.Time        `json:"timestamp"`
}

type BalancesEvent struct {
	Type     string        `json:"type"`
	Data     []BalanceData `json:"data"`
	Sequence int64         `json:"sequence"`
}

// webSocketMessage holds the fields that tell the frame kinds apart: a request
// acknowledgement has a method, a channel message has a channel.
type webSocketMessage struct {
	Method  string `json:"method"`
	Channel string `json:"channel"`
}

// ParseWebSocketMessage decodes a WebSocket v2 frame into its event type. It returns
// (nil, nil) for a channel it does not know.
func ParseWebSocketMessage(data []byte) (interface{}, error) {
	var msg webSocketMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return nil, fmt.Errorf("kraken: unable to parse websocket message %s: %w", data, err)
	}

	if msg.Method != "" {
		if msg.Method == MethodPong {
			return &PongEvent{}, nil
		}

		var resp WebSocketResponse
		if err := json.Unmarshal(data, &resp); err != nil {
			return nil, fmt.Errorf("kraken: unable to parse websocket response %s: %w", data, err)
		}

		return &resp, nil
	}

	var event interface{}
	switch msg.Channel {
	case ChannelHeartbeat:
		return &HeartbeatEvent{}, nil
	case ChannelStatus:
		event = &StatusEvent{}
	case ChannelBook:
		event = &BookEvent{}
	case ChannelTicker:
		event = &TickerEvent{}
	case ChannelTrade:
		event = &TradeEvent{}
	case ChannelOHLC:
		event = &OHLCEvent{}
	case ChannelExecutions:
		event = &ExecutionsEvent{}
	case ChannelBalances:
		event = &BalancesEvent{}
	default:
		return nil, nil
	}

	if err := json.Unmarshal(data, event); err != nil {
		return nil, fmt.Errorf("kraken: unable to parse %s message %s: %w", msg.Channel, data, err)
	}

	return event, nil
}
