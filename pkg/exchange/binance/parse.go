package binance

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/adshao/go-binance/v2/futures"
	"github.com/slack-go/slack"

	"github.com/adshao/go-binance/v2"
	"github.com/valyala/fastjson"

	"github.com/c9s/bbgo/pkg/exchange/binance/binanceapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

type EventType = string

const (
	EventTypeError                   EventType = "error"
	EventTypeKLine                   EventType = "kline"
	EventTypeOutboundAccountPosition EventType = "outboundAccountPosition"
	EventTypeOutboundAccountInfo     EventType = "outboundAccountInfo"
	EventTypeBalanceUpdate           EventType = "balanceUpdate"
	EventTypeExecutionReport         EventType = "executionReport"
	EventTypeDepthUpdate             EventType = "depthUpdate"
	EventTypeListenKeyExpired        EventType = "listenKeyExpired"
	EventTypeEventStreamTerminated   EventType = "eventStreamTerminated"
	EventTypeTrade                   EventType = "trade"
	EventTypeAggTrade                EventType = "aggTrade"
	EventTypeForceOrder              EventType = "forceOrder"
	EventTypeTwapUpdate              EventType = "TWAP_UPDATE"
	EventTypeLiabilityChange         EventType = "liabilityChange"
	EventTypeMarginLevelChange       EventType = "marginLevelChange"

	// EventTypeListStatus is for OCO order update
	// see https://developers.binance.com/docs/margin_trading/trade-data-stream/Event-Order-Update
	EventTypeListStatus EventType = "listStatus"

	// Our side defines the following event types since binance doesn't
	// define the event name from the server messages.
	//
	EventTypeBookTicker   EventType = "bookTicker"
	EventTypePartialDepth EventType = "partialDepth"

	// @group RiskDataStream
	EventTypeMarginLevelStatusChange EventType = "MARGIN_LEVEL_STATUS_CHANGE"
	EventTypeUserLiabilityChange     EventType = "USER_LIABILITY_CHANGE"

	EventServerShutdown EventType = "serverShutdown"
)

type EventBase struct {
	Event string                     `json:"e,case:strict"` // event name
	Time  types.MillisecondTimestamp `json:"E,case:strict"` // event time
}

/*
executionReport

	{
	  "e": "executionReport",        // Event type
	  "E": 1499405658658,            // Event time
	  "s": "ETHBTC",                 // Symbol
	  "c": "mUvoqJxFIILMdfAW5iGSOW", // Client order ID
	  "S": "BUY",                    // Side
	  "o": "LIMIT",                  // Order type
	  "f": "GTC",                    // Time in force
	  "q": "1.00000000",             // Order quantity
	  "p": "0.10264410",             // Order price
	  "P": "0.00000000",             // Stop price
	  "F": "0.00000000",             // Iceberg quantity
	  "g": -1,                       // OrderListId
	  "C": null,                     // Original client order ID; This is the ID of the order being canceled
	  "x": "NEW",                    // Current execution type
	  "X": "NEW",                    // Current order status
	  "r": "NONE",                   // Order reject reason; will be an error code.
	  "i": 4293153,                  // Order ID
	  "l": "0.00000000",             // Last executed quantity
	  "z": "0.00000000",             // Cumulative filled quantity
	  "L": "0.00000000",             // Last executed price
	  "n": "0",                      // Commission amount
	  "N": null,                     // Commission asset
	  "T": 1499405658657,            // Transaction time
	  "t": -1,                       // Trade ID
	  "I": 8641984,                  // Ignore
	  "w": true,                     // Is the order on the book?
	  "m": false,                    // Is this trade the maker side?
	  "M": false,                    // Ignore
	  "O": 1499405658657,            // Order creation time
	  "Z": "0.00000000",             // Cumulative quote asset transacted quantity
	  "Y": "0.00000000",             // Last quote asset transacted quantity (i.e. lastPrice * lastQty)
	  "Q": "0.00000000"              // Quote Order Quantity
	}
*/
type ExecutionReportEvent struct {
	EventBase

	Symbol string `json:"s,case:strict"`
	Side   string `json:"S,case:strict"`

	ClientOrderID         string `json:"c,case:strict"`
	OriginalClientOrderID string `json:"C,case:strict"`

	OrderType         string                     `json:"o,case:strict"`
	OrderCreationTime types.MillisecondTimestamp `json:"O,case:strict"`

	TimeInForce     string           `json:"f,case:strict"`
	IcebergQuantity fixedpoint.Value `json:"F,case:strict"`

	OrderQuantity      fixedpoint.Value `json:"q,case:strict"`
	QuoteOrderQuantity fixedpoint.Value `json:"Q,case:strict"`

	OrderPrice fixedpoint.Value `json:"p,case:strict"`
	StopPrice  fixedpoint.Value `json:"P,case:strict"`

	IsOnBook     bool                       `json:"w,case:strict"`
	WorkingTime  types.MillisecondTimestamp `json:"W,case:strict"`
	TrailingTime types.MillisecondTimestamp `json:"D,case:strict"`

	IsMaker bool `json:"m,case:strict"`
	Ignore  bool `json:"M,case:strict"`

	CommissionAmount fixedpoint.Value `json:"n,case:strict"`
	CommissionAsset  string           `json:"N,case:strict"`

	CurrentExecutionType string `json:"x,case:strict"`
	CurrentOrderStatus   string `json:"X,case:strict"`

	OrderID int64 `json:"i,case:strict"`
	Ignored int64 `json:"I,case:strict"`

	TradeID         int64                      `json:"t,case:strict"`
	TransactionTime types.MillisecondTimestamp `json:"T,case:strict"`

	LastExecutedQuantity fixedpoint.Value `json:"l,case:strict"`
	LastExecutedPrice    fixedpoint.Value `json:"L,case:strict"`

	CumulativeFilledQuantity               fixedpoint.Value `json:"z,case:strict"`
	CumulativeQuoteAssetTransactedQuantity fixedpoint.Value `json:"Z,case:strict"`

	LastQuoteAssetTransactedQuantity fixedpoint.Value `json:"Y,case:strict"`

	SelfTradePreventionMode *string `json:"V,case:strict"`
	PreventedMatchId        int64   `json:"v,case:strict"`
}

func (e *ExecutionReportEvent) Order(isMargin, isIsolated bool) (*types.Order, error) {
	switch e.CurrentExecutionType {
	case "NEW", "CANCELED", "REJECTED", "EXPIRED":
	case "REPLACED":
	case "TRADE": // For Order FILLED status. And the order has been completed.
	default:
		return nil, errors.New("execution report type is not for order")
	}

	orderCreationTime := e.OrderCreationTime.Time()
	return &types.Order{
		SubmitOrder: types.SubmitOrder{
			ClientOrderID: e.ClientOrderID,
			Symbol:        e.Symbol,
			Side:          toGlobalSideType(binance.SideType(e.Side)),
			Type:          toGlobalOrderType(binance.OrderType(e.OrderType)),
			Quantity:      e.OrderQuantity,
			Price:         e.OrderPrice,
			StopPrice:     e.StopPrice,
			TimeInForce:   types.TimeInForce(e.TimeInForce),
			ReduceOnly:    false,
			ClosePosition: false,
		},
		Exchange:         types.ExchangeBinance,
		IsWorking:        e.IsOnBook,
		OrderID:          uint64(e.OrderID),
		Status:           toGlobalOrderStatus(binance.OrderStatusType(e.CurrentOrderStatus)),
		ExecutedQuantity: e.CumulativeFilledQuantity,
		CreationTime:     types.Time(orderCreationTime),
		UpdateTime:       types.Time(orderCreationTime),
		IsMargin:         isMargin,
		IsIsolated:       isIsolated,
	}, nil
}

func (e *ExecutionReportEvent) Trade(isMargin, isIsolated bool) (*types.Trade, error) {
	if e.CurrentExecutionType != "TRADE" {
		return nil, errors.New("execution report is not a trade")
	}

	tt := e.TransactionTime.Time()
	return &types.Trade{
		ID:            uint64(e.TradeID),
		Exchange:      types.ExchangeBinance,
		Symbol:        e.Symbol,
		OrderID:       uint64(e.OrderID),
		Side:          toGlobalSideType(binance.SideType(e.Side)),
		Price:         e.LastExecutedPrice,
		Quantity:      e.LastExecutedQuantity,
		QuoteQuantity: e.LastQuoteAssetTransactedQuantity,
		IsBuyer:       e.Side == "BUY",
		IsMaker:       e.IsMaker,
		Time:          types.Time(tt),
		Fee:           e.CommissionAmount,
		FeeCurrency:   e.CommissionAsset,
		IsMargin:      isMargin,
		IsIsolated:    isIsolated,
	}, nil
}

/*
event: balanceUpdate

Balance Update occurs during the following:

Deposits or withdrawals from the account
Transfer of funds between accounts (e.g. Spot to Margin)

	{
	  "e": "balanceUpdate",         //KLineEvent Type
	  "E": 1573200697110,           //KLineEvent Time
	  "a": "BTC",                   //Asset
	  "d": "100.00000000",          //Balance Delta
	  "T": 1573200697068            //Clear Time
	}

This event is only for Spot
*/
type BalanceUpdateEvent struct {
	EventBase

	Asset     string                     `json:"a,case:strict"`
	Delta     fixedpoint.Value           `json:"d,case:strict"`
	ClearTime types.MillisecondTimestamp `json:"T,case:strict"`
}

func (e *BalanceUpdateEvent) SlackAttachment() slack.Attachment {
	return slack.Attachment{
		Title: "Binance Balance Update Event",
		Color: "warning",
		Fields: []slack.AttachmentField{
			{
				Title: "Asset",
				Value: e.Asset,
				Short: true,
			},
			{
				Title: "Delta",
				Value: e.Delta.String(),
				Short: true,
			},
			{
				Title: "Time",
				Value: e.ClearTime.String(),
				Short: true,
			},
		},
	}
}

/*
outboundAccountInfo

	{
	  "e": "outboundAccountInfo",   // KLineEvent type
	  "E": 1499405658849,           // KLineEvent time
	  "m": 0,                       // Maker commission rate (bips)
	  "t": 0,                       // Taker commission rate (bips)
	  "b": 0,                       // Buyer commission rate (bips)
	  "s": 0,                       // Seller commission rate (bips)
	  "T": true,                    // Can trade?
	  "W": true,                    // Can withdraw?
	  "D": true,                    // Can deposit?
	  "u": 1499405658848,           // Time of last account update
	  "B": [                        // AccountBalances array
	    {
	      "a": "LTC",               // Asset
	      "f": "17366.18538083",    // Free amount
	      "l": "0.00000000"         // Locked amount
	    },
	    {
	      "a": "BTC",
	      "f": "10537.85314051",
	      "l": "2.19464093"
	    },
	    {
	      "a": "ETH",
	      "f": "17902.35190619",
	      "l": "0.00000000"
	    },
	    {
	      "a": "BNC",
	      "f": "1114503.29769312",
	      "l": "0.00000000"
	    },
	    {
	      "a": "NEO",
	      "f": "0.00000000",
	      "l": "0.00000000"
	    }
	  ],
	  "P": [                       // Account Permissions
	        "SPOT"
	  ]
	}
*/
type Balance struct {
	Asset  string           `json:"a,case:strict"`
	Free   fixedpoint.Value `json:"f,case:strict"`
	Locked fixedpoint.Value `json:"l,case:strict"`
}

type OutboundAccountPositionEvent struct {
	EventBase

	LastAccountUpdateTime int       `json:"u,case:strict"`
	Balances              []Balance `json:"B,omitempty,case:strict"`
}

type OutboundAccountInfoEvent struct {
	EventBase

	MakerCommissionRate  int `json:"m,case:strict"`
	TakerCommissionRate  int `json:"t,case:strict"`
	BuyerCommissionRate  int `json:"b,case:strict"`
	SellerCommissionRate int `json:"s,case:strict"`

	CanTrade    bool `json:"T,case:strict"`
	CanWithdraw bool `json:"W,case:strict"`
	CanDeposit  bool `json:"D,case:strict"`

	LastAccountUpdateTime int `json:"u,case:strict"`

	Balances    []Balance `json:"B,omitempty,case:strict"`
	Permissions []string  `json:"P,omitempty,case:strict"`
}

type RateLimit struct {
	RateLimitType string `json:"rateLimitType"`
	Interval      string `json:"interval"`
	IntervalNum   int    `json:"intervalNum"`
	Limit         int    `json:"limit"`
	Count         int    `json:"count"`
}

type Error struct {
	Code    int    `json:"code"`
	Message string `json:"msg"`
}

type ResultEvent struct {
	ID     int            `json:"id,case:strict"`
	Error  *Error         `json:"error,omitempty"`
	Result map[string]any `json:"result,omitempty"`
	Status int            `json:"status"`
}

type TwapUpdateEvent struct {
	EventBase
	Update TwapUpdate `json:"tu,case:strict"`
}

type TwapUpdate struct {
	StrategyID       int64                      `json:"si,case:strict"`
	StrategyType     string                     `json:"st,case:strict"`
	Status           string                     `json:"ss,case:strict"`
	ExecutedQuantity fixedpoint.Value           `json:"eq,case:strict"`
	ExecutedAmount   fixedpoint.Value           `json:"ea,case:strict"`
	AveragePrice     fixedpoint.Value           `json:"ap,case:strict"`
	Symbol           string                     `json:"s,case:strict"`
	UpdateTime       types.MillisecondTimestamp `json:"ut,case:strict"`
}

type ErrorEvent struct {
	Id         int         `json:"id,case:strict"`
	Status     int         `json:"status"`
	Error      *Error      `json:"error"`
	RateLimits []RateLimit `json:"rateLimits,omitempty"`
}

var parserPool fastjson.ParserPool

func parseWebSocketEvent(message []byte) (interface{}, error) {
	parser := parserPool.Get()
	val, err := parser.ParseBytes(message)
	if err != nil {
		return nil, err
	}

	eventType := string(val.GetStringBytes("e"))
	if eventType == "" {
		if isBookTicker(val) {
			eventType = EventTypeBookTicker
		} else if isPartialDepth(val) {
			eventType = EventTypePartialDepth
		} else if eventWrapper := val.Get("event"); eventWrapper != nil {
			eventType = string(eventWrapper.GetStringBytes("e"))
			message = val.Get("event").MarshalTo(nil)
		} else if errVal := val.Get("error"); errVal != nil {
			eventType = EventTypeError
		}
	}

	switch eventType {

	case EventTypeError:
		var event ErrorEvent
		err = json.Unmarshal(message, &event)
		return &event, err

	case EventTypeOutboundAccountPosition:
		var event OutboundAccountPositionEvent
		err = json.Unmarshal(message, &event)
		return &event, err

	case EventTypeOutboundAccountInfo:
		var event OutboundAccountInfoEvent
		err = json.Unmarshal(message, &event)
		return &event, err

	case EventTypeBalanceUpdate:
		var event BalanceUpdateEvent
		err = json.Unmarshal(message, &event)
		return &event, err

	case EventTypeExecutionReport:
		var event ExecutionReportEvent
		err = json.Unmarshal(message, &event)
		return &event, err

	case EventTypeDepthUpdate:
		return parseDepthEvent(val)

	case EventTypeListStatus:
		// TODO: handle OCO update

	case EventTypeTrade:
		var event MarketTradeEvent
		err = json.Unmarshal(message, &event)
		return &event, err

	case EventTypeBookTicker:
		var event BookTickerEvent
		err := json.Unmarshal(message, &event)
		event.Event = eventType
		return &event, err

	case EventTypePartialDepth:
		var depth binanceapi.Depth
		err := json.Unmarshal(message, &depth)
		return &PartialDepthEvent{
			EventBase: EventBase{
				Event: EventTypePartialDepth,
				Time:  types.MillisecondTimestamp(time.Now()),
			},
			Depth: depth,
		}, err

	case EventTypeKLine:
		var event KLineEvent
		err := json.Unmarshal(message, &event)
		return &event, err

	case EventTypeListenKeyExpired:
		var event ListenKeyExpired
		err = json.Unmarshal(message, &event)
		return &event, err

	case EventTypeEventStreamTerminated:
		var event EventStreamTerminated
		err = json.Unmarshal(message, &event)
		return &event, err

	case EventTypeAggTrade:
		var event AggTradeEvent
		err = json.Unmarshal(message, &event)
		return &event, err

	case EventTypeForceOrder:
		var event ForceOrderEvent
		err = json.Unmarshal(message, &event)
		return &event, err
	case EventTypeTwapUpdate:
		var event TwapUpdateEvent
		err = json.Unmarshal(message, &event)
		return &event, err
	case EventServerShutdown:
		var event ServerShutdownEvent
		err = json.Unmarshal(message, &event)
		return &event, err
	case EventTypeMarginLevelChange:
		var event MarginLevelChangeEvent
		err = json.Unmarshal(message, &event)
		return &event, err
	case EventTypeLiabilityChange:
		var event LiabilityChangeEvent
		err = json.Unmarshal(message, &event)
		return &event, err
	}

	// events for futures
	switch eventType {

	// futures market data stream
	// ========================================================
	case "continuous_kline":
		var event ContinuousKLineEvent
		err = json.Unmarshal([]byte(message), &event)
		return &event, err

	case "markPriceUpdate":
		var event MarkPriceUpdateEvent
		err = json.Unmarshal([]byte(message), &event)
		return &event, err

	case "indexPrice_kline":
		var event IndexPriceKLineEvent
		err = json.Unmarshal([]byte(message), &event)
		return &event, err

	// futures user data stream
	// ========================================================
	case "ORDER_TRADE_UPDATE":
		var event OrderTradeUpdateEvent
		err = json.Unmarshal([]byte(message), &event)
		return &event, err

	case "TRADE_LITE":
		var event OrderTradeLiteUpdateEvent
		err = json.Unmarshal([]byte(message), &event)
		return &event, err

	// Event: Balance and Position Update
	case "ACCOUNT_UPDATE":
		var event AccountUpdateEvent
		err = json.Unmarshal([]byte(message), &event)
		return &event, err

	// Event: Order Update
	case "ACCOUNT_CONFIG_UPDATE":
		var event AccountConfigUpdateEvent
		err = json.Unmarshal([]byte(message), &event)
		return &event, err

	case "MARGIN_CALL":
		var event MarginCallEvent
		err = json.Unmarshal([]byte(message), &event)
		return &event, err

	case "ALGO_UPDATE":
		var event AlgoOrderUpdateEvent
		err = json.Unmarshal([]byte(message), &event)
		return &event, err

	default:
		id := val.GetInt("id")
		if id > 0 {
			return &ResultEvent{ID: id}, nil
		}
	}

	return nil, fmt.Errorf("unsupported binance websocket message: %s", message)
}

//	{
//	  "event": {
//	    "e": "serverShutdown", // Event Type
//	    "E": 1770123456789     // Event Time
//	  }
//	}
type ServerShutdownEvent struct {
	EventBase
}

/*
LiabilityChangeEvent is pushed on the margin user data stream (listen key v2) when a liability changes.
See https://developers.binance.com/en/docs/products/margin-trading/change-log#2026-09-25

	{
	  "e": "liabilityChange",
	  "E": 1797300310302,
	  "t": "INTEREST",              // BORROW, REPAY, INTEREST or DEBT_CHANGE
	  "L": [{
	    "a": "BNB",                 // asset
	    "p": "0.00000000",          // principal
	    "i": "0.03484837"           // interest
	  }],
	  "is": false                   // undocumented, presumably isolated margin
	}
*/
type LiabilityChangeEvent struct {
	EventBase

	Type        string            `json:"t,case:strict"`
	Liabilities []LiabilityChange `json:"L,case:strict"`
	IsIsolated  bool              `json:"is,case:strict"`
}

type LiabilityChange struct {
	Asset     string           `json:"a,case:strict"`
	Principal fixedpoint.Value `json:"p,case:strict"`
	Interest  fixedpoint.Value `json:"i,case:strict"`
}

/*
MarginLevelChangeEvent is pushed on the margin user data stream (listen key v2) when the margin level status changes.
See https://developers.binance.com/en/docs/products/margin-trading/change-log#2026-09-25

	{
	  "e": "marginLevelChange",
	  "E": 1789055758837,
	  "l": "1.2",                   // margin level
	  "s": "MARGIN_CALL"            // margin level status
	}
*/
type MarginLevelChangeEvent struct {
	EventBase

	MarginLevel fixedpoint.Value `json:"l,case:strict"`
	Status      string           `json:"s,case:strict"`
}

// isBookTicker document ref :https://binance-docs.github.io/apidocs/spot/en/#individual-symbol-book-ticker-streams
// use key recognition because there's no identification in the content.
func isBookTicker(val *fastjson.Value) bool {
	return val.Exists("u") && val.Exists("s") &&
		val.Exists("b") && val.Exists("B") &&
		val.Exists("a") && val.Exists("A")
}

func isPartialDepth(val *fastjson.Value) bool {
	return val.Exists("lastUpdateId") &&
		val.Exists("bids") && val.Exists("bids")
}

type DepthEntry struct {
	PriceLevel fixedpoint.Value
	Quantity   fixedpoint.Value
}

type DepthEvent struct {
	EventBase

	Symbol           string `json:"s,case:strict"`
	FirstUpdateID    int64  `json:"U,case:strict"`
	FinalUpdateID    int64  `json:"u,case:strict"`
	PreviousUpdateID int64  `json:"pu,case:strict"`

	Bids types.PriceVolumeSlice `json:"b,case:strict"`
	Asks types.PriceVolumeSlice `json:"a,case:strict"`
}

func (e *DepthEvent) String() (o string) {
	o += fmt.Sprintf("Depth %s bid/ask = ", e.Symbol)

	if len(e.Bids) == 0 {
		o += "empty"
	} else {
		o += e.Bids[0].Price.String()
	}

	o += "/"

	if len(e.Asks) == 0 {
		o += "empty"
	} else {
		o += e.Asks[0].Price.String()
	}

	o += fmt.Sprintf(" %d ~ %d", e.FirstUpdateID, e.FinalUpdateID)
	return o
}

func (e *DepthEvent) OrderBook() (book types.SliceOrderBook) {
	book.Symbol = e.Symbol
	book.Time = e.EventBase.Time.Time()

	// already in descending order
	book.Bids = e.Bids
	book.Asks = e.Asks
	return book
}

func parseDepthEntry(val *fastjson.Value) (pv types.PriceVolume, err error) {
	arr, err := val.Array()
	if err != nil {
		return pv, err
	}

	if len(arr) < 2 {
		err = errors.New("incorrect depth entry element length")
		return pv, err
	}

	pv.Price, err = fixedpoint.NewFromString(string(arr[0].GetStringBytes()))
	if err != nil {
		return pv, err
	}

	pv.Volume, err = fixedpoint.NewFromString(string(arr[1].GetStringBytes()))
	if err != nil {
		return pv, err
	}

	return pv, err
}

func parseDepthEvent(val *fastjson.Value) (depth *DepthEvent, err error) {
	depth = &DepthEvent{
		EventBase: EventBase{
			Event: string(val.GetStringBytes("e")),
			Time:  types.NewMillisecondTimestampFromInt(val.GetInt64("E")),
		},
		Symbol:           string(val.GetStringBytes("s")),
		FirstUpdateID:    val.GetInt64("U"),
		FinalUpdateID:    val.GetInt64("u"),
		PreviousUpdateID: val.GetInt64("pu"),
		Bids:             make(types.PriceVolumeSlice, 0, 50),
		Asks:             make(types.PriceVolumeSlice, 0, 50),
	}

	for _, ev := range val.GetArray("b") {
		entry, err2 := parseDepthEntry(ev)
		if err2 != nil {
			err = err2
			continue
		}

		depth.Bids = append(depth.Bids, entry)
	}

	for _, ev := range val.GetArray("a") {
		entry, err2 := parseDepthEntry(ev)
		if err2 != nil {
			err = err2
			continue
		}

		depth.Asks = append(depth.Asks, entry)
	}

	return depth, err
}

type ForceOrderEventInner struct {
	Symbol                string                     `json:"s,case:strict"`
	TradeTime             types.MillisecondTimestamp `json:"T,case:strict"`
	Side                  string                     `json:"S,case:strict"`
	OrderType             string                     `json:"o,case:strict"`
	TimeInForce           string                     `json:"f,case:strict"`
	Quantity              fixedpoint.Value           `json:"q,case:strict"`
	Price                 fixedpoint.Value           `json:"p,case:strict"`
	AveragePrice          fixedpoint.Value           `json:"ap,case:strict"`
	OrderStatus           string                     `json:"X,case:strict"`
	LastFilledQuantity    fixedpoint.Value           `json:"l,case:strict"`
	LastFilledAccQuantity fixedpoint.Value           `json:"z,case:strict"`
}

type ForceOrderEvent struct {
	EventBase
	Order ForceOrderEventInner `json:"o,case:strict"`
}

func (e *ForceOrderEvent) LiquidationInfo() types.LiquidationInfo {
	o := e.Order
	return types.LiquidationInfo{
		Symbol:       o.Symbol,
		Side:         types.SideType(o.Side),
		OrderType:    types.OrderType(o.OrderType),
		TimeInForce:  types.TimeInForce(o.TimeInForce),
		Quantity:     o.Quantity,
		Price:        o.Price,
		AveragePrice: o.AveragePrice,
		OrderStatus:  types.OrderStatus(o.OrderStatus),
		TradeTime:    types.Time(o.TradeTime),
	}
}

/*
ForceOrderEvent

{
   "E" : 1689303434028,
   "e" : "forceOrder",
   "o" : {
      "S" : "BUY", // Side
      "T" : 1689303434025, // Order Trade Time
      "X" : "FILLED", // Order Status
      "ap" : "2011.09", // Average Price
      "f" : "IOC", // TimeInForce
      "l" : "0.003", // Last filled Quantity
      "o" : "LIMIT", // Order Type
      "p" : "2021.37", // Price
      "q" : "0.003", // Original Quantity
      "s" : "ETHUSDT", // Symbol
      "z" : "0.003" // Order Filed Accumulated Quantity
   }
}
*/

type MarketTradeEvent struct {
	EventBase
	Symbol   string           `json:"s,case:strict"`
	Quantity fixedpoint.Value `json:"q,case:strict"`
	Price    fixedpoint.Value `json:"p,case:strict"`

	BuyerOrderId  int64 `json:"b,case:strict"`
	SellerOrderId int64 `json:"a,case:strict"`

	OrderTradeTime int64 `json:"T,case:strict"`
	TradeId        int64 `json:"t,case:strict"`

	IsMaker bool `json:"m,case:strict"`
	Dummy   bool `json:"M,case:strict"`
}

/*

market trade

{
  "e": "trade",     // Event type
  "E": 123456789,   // Event time
  "s": "BNBBTC",    // Symbol
  "t": 12345,       // Trade ID
  "p": "0.001",     // Price
  "q": "100",       // Quantity
  "b": 88,          // Buyer order ID
  "a": 50,          // Seller order ID
  "T": 123456785,   // Trade time
  "m": true,        // Is the buyer the market maker?
  "M": true         // Ignore
}

*/

func (e *MarketTradeEvent) Trade() types.Trade {
	tt := time.Unix(0, e.OrderTradeTime*int64(time.Millisecond))
	var orderId int64
	var side types.SideType
	var isBuyer bool
	if e.IsMaker {
		orderId = e.SellerOrderId // seller is taker
		side = types.SideTypeSell
		isBuyer = false
	} else {
		orderId = e.BuyerOrderId // buyer is taker
		side = types.SideTypeBuy
		isBuyer = true
	}
	return types.Trade{
		ID:            uint64(e.TradeId),
		Exchange:      types.ExchangeBinance,
		Symbol:        e.Symbol,
		OrderID:       uint64(orderId),
		Side:          side,
		Price:         e.Price,
		Quantity:      e.Quantity,
		QuoteQuantity: e.Quantity.Mul(e.Price),
		IsBuyer:       isBuyer,
		IsMaker:       e.IsMaker,
		Time:          types.Time(tt),
		Fee:           fixedpoint.Zero,
		FeeCurrency:   "",
	}
}

type AggTradeEvent struct {
	EventBase
	Symbol         string           `json:"s,case:strict"`
	Quantity       fixedpoint.Value `json:"q,case:strict"`
	Price          fixedpoint.Value `json:"p,case:strict"`
	FirstTradeId   int64            `json:"f,case:strict"`
	LastTradeId    int64            `json:"l,case:strict"`
	OrderTradeTime int64            `json:"T,case:strict"`
	IsMaker        bool             `json:"m,case:strict"`
	Dummy          bool             `json:"M,case:strict"`
}

/*
aggregate trade
{
  "e": "aggTrade",  // Event type
  "E": 123456789,   // Event time
  "s": "BNBBTC",    // Symbol
  "a": 12345,       // Aggregate trade ID
  "p": "0.001",     // Price
  "q": "100",       // Quantity
  "f": 100,         // First trade ID
  "l": 105,         // Last trade ID
  "T": 123456785,   // Trade time
  "m": true,        // Is the buyer the market maker?
  "M": true         // Ignore
}
*/

func (e *AggTradeEvent) Trade() types.Trade {
	tt := time.Unix(0, e.OrderTradeTime*int64(time.Millisecond))
	var side types.SideType
	var isBuyer bool
	if e.IsMaker {
		side = types.SideTypeSell
		isBuyer = false
	} else {
		side = types.SideTypeBuy
		isBuyer = true
	}
	return types.Trade{
		ID:            uint64(e.LastTradeId),
		Exchange:      types.ExchangeBinance,
		Symbol:        e.Symbol,
		OrderID:       0,
		Side:          side,
		Price:         e.Price,
		Quantity:      e.Quantity,
		QuoteQuantity: e.Quantity.Mul(e.Price),
		IsBuyer:       isBuyer,
		IsMaker:       e.IsMaker,
		Time:          types.Time(tt),
		Fee:           fixedpoint.Zero,
		FeeCurrency:   "",
	}
}

type KLine struct {
	StartTime int64 `json:"t,case:strict"`
	EndTime   int64 `json:"T,case:strict"`

	Symbol   string `json:"s,case:strict"`
	Interval string `json:"i,case:strict"`

	Open  fixedpoint.Value `json:"o,case:strict"`
	Close fixedpoint.Value `json:"c,case:strict"`
	High  fixedpoint.Value `json:"h,case:strict"`
	Low   fixedpoint.Value `json:"l,case:strict"`

	Volume      fixedpoint.Value `json:"v,case:strict"` // base asset volume (like 10 BTC)
	QuoteVolume fixedpoint.Value `json:"q,case:strict"` // quote asset volume

	TakerBuyBaseAssetVolume  fixedpoint.Value `json:"V,case:strict"` // taker buy base asset volume (like 10 BTC)
	TakerBuyQuoteAssetVolume fixedpoint.Value `json:"Q,case:strict"` // taker buy quote asset volume (like 1000USDT)

	LastTradeID    int   `json:"L,case:strict"`
	NumberOfTrades int64 `json:"n,case:strict"`
	Closed         bool  `json:"x,case:strict"`
}

/*

kline

{
  "e": "kline",     // KLineEvent type
  "E": 123456789,   // KLineEvent time
  "s": "BNBBTC",    // Symbol
  "k": {
    "t": 123400000, // Kline start time
    "T": 123460000, // Kline close time
    "s": "BNBBTC",  // Symbol
    "i": "1m",      // Interval
    "f": 100,       // First trade ID
    "L": 200,       // Last trade ID
    "o": "0.0010",  // Open price
    "c": "0.0020",  // Close price
    "h": "0.0025",  // High price
    "l": "0.0015",  // Low price
    "v": "1000",    // Base asset volume
    "n": 100,       // Number of trades
    "x": false,     // Is this kline closed?
    "q": "1.0000",  // Quote asset volume
    "V": "500",     // Taker buy base asset volume
    "Q": "0.500",   // Taker buy quote asset volume
    "B": "123456"   // Ignore
  }
}

*/

type KLineEvent struct {
	EventBase
	Symbol string `json:"s,case:strict"`
	KLine  KLine  `json:"k,omitempty,case:strict"`
}

func (k *KLine) KLine() types.KLine {
	return types.KLine{
		Exchange:                 types.ExchangeBinance,
		Symbol:                   k.Symbol,
		Interval:                 types.Interval(k.Interval),
		StartTime:                types.NewTimeFromUnix(0, k.StartTime*int64(time.Millisecond)),
		EndTime:                  types.NewTimeFromUnix(0, k.EndTime*int64(time.Millisecond)),
		Open:                     k.Open,
		Close:                    k.Close,
		High:                     k.High,
		Low:                      k.Low,
		Volume:                   k.Volume,
		QuoteVolume:              k.QuoteVolume,
		TakerBuyBaseAssetVolume:  k.TakerBuyBaseAssetVolume,
		TakerBuyQuoteAssetVolume: k.TakerBuyQuoteAssetVolume,
		LastTradeID:              uint64(k.LastTradeID),
		NumberOfTrades:           uint64(k.NumberOfTrades),
		Closed:                   k.Closed,
	}
}

type ListenKeyExpired struct {
	EventBase
}

// EventStreamTerminated is sent after the listen key of the margin user data
// stream (V2) is closed via DELETE /sapi/v2/margin/listen-key.
type EventStreamTerminated struct {
	EventBase
}

type MarkPriceUpdateEvent struct {
	EventBase

	Symbol string `json:"s,case:strict"`

	MarkPrice      fixedpoint.Value `json:"p,case:strict"`
	IndexPrice     fixedpoint.Value `json:"i,case:strict"`
	EstimatedPrice fixedpoint.Value `json:"P,case:strict"`

	FundingRate     fixedpoint.Value `json:"r,case:strict"`
	NextFundingTime int64            `json:"T,case:strict"`
}

/*
{
  "e": "markPriceUpdate",     // Event type
  "E": 1562305380000,         // Event time
  "s": "BTCUSDT",             // Symbol
  "p": "11794.15000000",      // Mark price
  "i": "11784.62659091",      // Index price
  "P": "11784.25641265",      // Estimated Settle Price, only useful in the last hour before the settlement starts
  "r": "0.00038167",          // Funding rate
  "T": 1562306400000          // Next funding time
}
*/

type ContinuousKLineEvent struct {
	EventBase
	Symbol string `json:"ps,case:strict"`
	CT     string `json:"ct,case:strict"`
	KLine  KLine  `json:"k,omitempty,case:strict"`
}

/*
{
  "e":"continuous_kline",   // Event type
  "E":1607443058651,        // Event time
  "ps":"BTCUSDT",           // Pair
  "ct":"PERPETUAL"          // Contract type
  "k":{
    "t":1607443020000,      // Kline start time
    "T":1607443079999,      // Kline close time
    "i":"1m",               // Interval
    "f":116467658886,       // First trade ID
    "L":116468012423,       // Last trade ID
    "o":"18787.00",         // Open price
    "c":"18804.04",         // Close price
    "h":"18804.04",         // High price
    "l":"18786.54",         // Low price
    "v":"197.664",          // volume
    "n": 543,               // Number of trades
    "x":false,              // Is this kline closed?
    "q":"3715253.19494",    // Quote asset volume
    "V":"184.769",          // Taker buy volume
    "Q":"3472925.84746",    //Taker buy quote asset volume
    "B":"0"                 // Ignore
  }
}
*/

type IndexPriceKLineEvent struct {
	EventBase
	Symbol string `json:"ps,case:strict"`
	KLine  KLine  `json:"k,omitempty,case:strict"`
}

/*
{
  "e":"indexPrice_kline",   // Event type
  "E":1591267070033,        // Event time
  "ps":"BTCUSD",            // Pair
  "k":{
    "t":1591267020000,      // Kline start time
    "T":1591267079999,      // Kline close time
    "s":"0",                // Ignore, placeholder for kline symbol
    "i":"1m",               // Interval
    "f":1591267020000,      // First updated time
    "L":1591267070000,      // Last updated time
    "o":"9542.21900000",    // Open price
    "c":"9542.50440000",    // Close price
    "h":"9542.71640000",    // High price
    "l":"9542.21040000",    // Low price
    "v":"0",                // Ignore
    "n": 51,                // Ignore
    "x":false,              // Is this kline closed?
    "q":"0",                // Ignore
    "V":"0",                // Ignore
    "Q":"0",                // Ignore
    "B":"0"                 // Ignore
  }
}
*/

// Similar to the ExecutionReportEvent's fields. But with totally different json key.
// e.g., Stop price. So that, we can not merge them.
type OrderTrade struct {
	Symbol           string           `json:"s,case:strict"`
	ClientOrderID    string           `json:"c,case:strict"`
	Side             string           `json:"S,case:strict"`
	OrderType        string           `json:"o,case:strict"`
	TimeInForce      string           `json:"f,case:strict"`
	OriginalQuantity fixedpoint.Value `json:"q,case:strict"`
	OriginalPrice    fixedpoint.Value `json:"p,case:strict"`

	AveragePrice         fixedpoint.Value `json:"ap,case:strict"`
	StopPrice            fixedpoint.Value `json:"sp,case:strict"`
	CurrentExecutionType string           `json:"x,case:strict"`
	CurrentOrderStatus   string           `json:"X,case:strict"`

	OrderId                        int64            `json:"i,case:strict"`
	OrderLastFilledQuantity        fixedpoint.Value `json:"l,case:strict"`
	OrderFilledAccumulatedQuantity fixedpoint.Value `json:"z,case:strict"`
	LastFilledPrice                fixedpoint.Value `json:"L,case:strict"`

	CommissionAmount fixedpoint.Value `json:"n,case:strict"`
	CommissionAsset  string           `json:"N,case:strict"`

	OrderTradeTime types.MillisecondTimestamp `json:"T,case:strict"`
	TradeId        int64                      `json:"t,case:strict"`

	BidsNotional string `json:"b,case:strict"`
	AskNotional  string `json:"a,case:strict"`

	IsMaker      bool `json:"m,case:strict"`
	IsReduceOnly bool ` json:"r,case:strict"`

	StopPriceWorkingType string `json:"wt,case:strict"`
	OriginalOrderType    string `json:"ot,case:strict"`
	PositionSide         string `json:"ps,case:strict"`
	RealizedProfit       string `json:"rp,case:strict"`
}

type OrderTradeUpdateEvent struct {
	EventBase
	Transaction int64      `json:"T,case:strict"`
	OrderTrade  OrderTrade `json:"o,case:strict"`
}

// {

// 	"e":"ORDER_TRADE_UPDATE",     // Event Type
// 	"E":1568879465651,            // Event Time
// 	"T":1568879465650,            // Transaction Time
// 	"o":{
// 	  "s":"BTCUSDT",              // Symbol
// 	  "c":"TEST",                 // Client Order Id
// 		// special client order id:
// 		// starts with "autoclose-": liquidation order
// 		// "adl_autoclose": ADL auto close order
// 	  "S":"SELL",                 // Side
// 	  "o":"TRAILING_STOP_MARKET", // Order Type
// 	  "f":"GTC",                  // Time in Force
// 	  "q":"0.001",                // Original Quantity
// 	  "p":"0",                    // Original Price
// 	  "ap":"0",                   // Average Price
// 	  "sp":"7103.04",             // Stop Price. Please ignore with TRAILING_STOP_MARKET order
// 	  "x":"NEW",                  // Execution Type
// 	  "X":"NEW",                  // Order Status
// 	  "i":8886774,                // Order Id
// 	  "l":"0",                    // Order Last Filled Quantity
// 	  "z":"0",                    // Order Filled Accumulated Quantity
// 	  "L":"0",                    // Last Filled Price
// 	  "N":"USDT",             // Commission Asset, will not push if no commission
// 	  "n":"0",                // Commission, will not push if no commission
// 	  "T":1568879465651,          // Order Trade Time
// 	  "t":0,                      // Trade Id
// 	  "b":"0",                    // Bids Notional
// 	  "a":"9.91",                 // Ask Notional
// 	  "m":false,                  // Is this trade the maker side?
// 	  "R":false,                  // Is this reduce only
// 	  "wt":"CONTRACT_PRICE",      // Stop Price Working Type
// 	  "ot":"TRAILING_STOP_MARKET",    // Original Order Type
// 	  "ps":"LONG",                        // Position Side
// 	  "cp":false,                     // If Close-All, pushed with conditional order
// 	  "AP":"7476.89",             // Activation Price, only puhed with TRAILING_STOP_MARKET order
// 	  "cr":"5.0",                 // Callback Rate, only puhed with TRAILING_STOP_MARKET order
// 	  "rp":"0"                            // Realized Profit of the trade
// 	}

//   }

func (e *OrderTradeUpdateEvent) OrderFutures(isIsolated bool) (*types.Order, error) {

	switch e.OrderTrade.CurrentExecutionType {
	case "NEW", "CANCELED", "EXPIRED":
	case "CALCULATED - Liquidation Execution":
	case "TRADE": // For Order FILLED status. And the order has been completed.
	default:
		return nil, errors.New("execution report type is not for futures order")
	}

	return &types.Order{
		Exchange: types.ExchangeBinance,
		SubmitOrder: types.SubmitOrder{
			Symbol:        e.OrderTrade.Symbol,
			ClientOrderID: e.OrderTrade.ClientOrderID,
			Side:          toGlobalFuturesSideType(futures.SideType(e.OrderTrade.Side)),
			Type:          toGlobalFuturesOrderType(futures.OrderType(e.OrderTrade.OrderType)),
			Quantity:      e.OrderTrade.OriginalQuantity,
			Price:         e.OrderTrade.OriginalPrice,
			StopPrice:     e.OrderTrade.StopPrice,
			TimeInForce:   types.TimeInForce(e.OrderTrade.TimeInForce),
		},
		OrderID:          uint64(e.OrderTrade.OrderId),
		Status:           toGlobalFuturesOrderStatus(futures.OrderStatusType(e.OrderTrade.CurrentOrderStatus)),
		ExecutedQuantity: e.OrderTrade.OrderFilledAccumulatedQuantity,
		CreationTime:     types.Time(e.OrderTrade.OrderTradeTime.Time()), // FIXME: find the correct field for creation time
		UpdateTime:       types.Time(e.OrderTrade.OrderTradeTime.Time()),
		IsFutures:        true,
		IsIsolated:       isIsolated,
	}, nil
}

func (e *OrderTradeUpdateEvent) TradeFutures(isIsolated bool) (*types.Trade, error) {
	if e.OrderTrade.CurrentExecutionType != "TRADE" {
		return nil, errors.New("execution report is not a futures trade")
	}

	return &types.Trade{
		ID:            uint64(e.OrderTrade.TradeId),
		Exchange:      types.ExchangeBinance,
		Symbol:        e.OrderTrade.Symbol,
		OrderID:       uint64(e.OrderTrade.OrderId),
		Side:          toGlobalSideType(binance.SideType(e.OrderTrade.Side)),
		Price:         e.OrderTrade.LastFilledPrice,
		Quantity:      e.OrderTrade.OrderLastFilledQuantity,
		QuoteQuantity: e.OrderTrade.LastFilledPrice.Mul(e.OrderTrade.OrderLastFilledQuantity),
		IsBuyer:       e.OrderTrade.Side == "BUY",
		IsMaker:       e.OrderTrade.IsMaker,
		Time:          types.Time(e.OrderTrade.OrderTradeTime.Time()),
		Fee:           e.OrderTrade.CommissionAmount,
		FeeCurrency:   e.OrderTrade.CommissionAsset,
		IsFutures:     true,
		IsIsolated:    isIsolated,
	}, nil
}

type FuturesStreamBalance struct {
	Asset              string           `json:"a,case:strict"`
	WalletBalance      fixedpoint.Value `json:"wb,case:strict"`
	CrossWalletBalance fixedpoint.Value `json:"cw,case:strict"`
	BalanceChange      fixedpoint.Value `json:"bc,case:strict"`
}

type FuturesStreamPosition struct {
	Symbol                 string           `json:"s,case:strict"`
	PositionAmount         fixedpoint.Value `json:"pa,case:strict"`
	EntryPrice             fixedpoint.Value `json:"ep,case:strict"`
	AccumulatedRealizedPnL fixedpoint.Value `json:"cr,case:strict"` // (Pre-fee) Accumulated Realized PnL
	UnrealizedPnL          fixedpoint.Value `json:"up,case:strict"`
	MarginType             string           `json:"mt,case:strict"`
	IsolatedWallet         fixedpoint.Value `json:"iw,case:strict"`
	PositionSide           string           `json:"ps,case:strict"`
}

type AccountUpdateEventReasonType string

const (
	AccountUpdateEventReasonDeposit          AccountUpdateEventReasonType = "DEPOSIT"
	AccountUpdateEventReasonWithdraw         AccountUpdateEventReasonType = "WITHDRAW"
	AccountUpdateEventReasonOrder            AccountUpdateEventReasonType = "ORDER"
	AccountUpdateEventReasonFundingFee       AccountUpdateEventReasonType = "FUNDING_FEE"
	AccountUpdateEventReasonMarginTransfer   AccountUpdateEventReasonType = "MARGIN_TRANSFER"
	AccountUpdateEventReasonMarginTypeChange AccountUpdateEventReasonType = "MARGIN_TYPE_CHANGE"
	AccountUpdateEventReasonAssetTransfer    AccountUpdateEventReasonType = "ASSET_TRANSFER"
	AccountUpdateEventReasonAdminDeposit     AccountUpdateEventReasonType = "ADMIN_DEPOSIT"
	AccountUpdateEventReasonAdminWithdraw    AccountUpdateEventReasonType = "ADMIN_WITHDRAW"
)

type AccountUpdate struct {
	// m: DEPOSIT WITHDRAW
	// ORDER FUNDING_FEE
	// WITHDRAW_REJECT ADJUSTMENT
	// INSURANCE_CLEAR
	// ADMIN_DEPOSIT ADMIN_WITHDRAW
	// MARGIN_TRANSFER MARGIN_TYPE_CHANGE
	// ASSET_TRANSFER
	// OPTIONS_PREMIUM_FEE OPTIONS_SETTLE_PROFIT
	// AUTO_EXCHANGE
	// COIN_SWAP_DEPOSIT COIN_SWAP_WITHDRAW
	EventReasonType AccountUpdateEventReasonType `json:"m,case:strict"`
	Balances        []FuturesStreamBalance       `json:"B,omitempty,case:strict"`
	Positions       []FuturesStreamPosition      `json:"P,omitempty,case:strict"`
}

type MarginCallEvent struct {
	EventBase

	CrossWalletBalance fixedpoint.Value `json:"cw,case:strict"`
	P                  []struct {
		Symbol                    string           `json:"s,case:strict"`
		PositionSide              string           `json:"ps,case:strict"`
		PositionAmount            fixedpoint.Value `json:"pa,case:strict"`
		MarginType                string           `json:"mt,case:strict"`
		IsolatedWallet            fixedpoint.Value `json:"iw,case:strict"`
		MarkPrice                 fixedpoint.Value `json:"mp,case:strict"`
		UnrealizedPnL             fixedpoint.Value `json:"up,case:strict"`
		MaintenanceMarginRequired fixedpoint.Value `json:"mm,case:strict"`
	} `json:"p,case:strict"` // Position(s) of Margin Call
}

// AccountUpdateEvent is only used in the futures user data stream
type AccountUpdateEvent struct {
	EventBase
	Transaction   int64         `json:"T,case:strict"`
	AccountUpdate AccountUpdate `json:"a,case:strict"`
}

type AccountConfigUpdateEvent struct {
	EventBase
	Transaction int64 `json:"T,case:strict"`

	// When the leverage of a trade pair changes,
	// the payload will contain the object ac to represent the account configuration of the trade pair,
	// where s represents the specific trade pair and l represents the leverage
	AccountConfig struct {
		Symbol   string           `json:"s,case:strict"`
		Leverage fixedpoint.Value `json:"l,case:strict"`
	} `json:"ac,case:strict"`

	// When the user Multi-Assets margin mode changes the payload will contain the object ai representing the user account configuration,
	// where j represents the user Multi-Assets margin mode
	MarginModeConfig struct {
		MultiAssetsMode bool `json:"j,case:strict"`
	} `json:"ai,case:strict"`
}

/*
	{
	  "lastUpdateId": 160,  // Last update ID
	  "bids": [             // Bids to be updated
	    [
	      "0.0024",         // Price level to be updated
	      "10"              // Quantity
	    ]
	  ],
	  "asks": [             // Asks to be updated
	    [
	      "0.0026",         // Price level to be updated
	      "100"             // Quantity
	    ]
	  ]
	}
*/
type PartialDepthEvent struct {
	EventBase

	binanceapi.Depth
}

/*
	{
	  "u":400900217,     // order book updateId
	  "s":"BNBUSDT",     // symbol
	  "b":"25.35190000", // best bid price
	  "B":"31.21000000", // best bid qty
	  "a":"25.36520000", // best ask price
	  "A":"40.66000000"  // best ask qty
	}
*/
type BookTickerEvent struct {
	EventBase
	UpdateID int64            `json:"u,case:strict"`
	Symbol   string           `json:"s,case:strict"`
	Buy      fixedpoint.Value `json:"b,case:strict"`
	BuySize  fixedpoint.Value `json:"B,case:strict"`
	Sell     fixedpoint.Value `json:"a,case:strict"`
	SellSize fixedpoint.Value `json:"A,case:strict"`
}

func (k *BookTickerEvent) BookTicker() types.BookTicker {
	return types.BookTicker{
		Symbol:   k.Symbol,
		Buy:      k.Buy,
		BuySize:  k.BuySize,
		Sell:     k.Sell,
		SellSize: k.SellSize,
	}
}

/*
{
	"e":"TRADE_LITE",             // Event Type
	"E":1721895408092,            // Event Time
	"T":1721895408214,            // Transaction Time
	"s":"BTCUSDT",                // Symbol
	"q":"0.001",                  // Original Quantity
	"p":"0",                      // Original Price
	"m":false,                    // Is this trade the maker side?
	"c":"z8hcUoOsqEdKMeKPSABslD", // Client Order Id
	"S":"BUY",                    // Side
	"L":"64089.20",               // Last Filled Price
	"l":"0.040",                  // Order Last Filled Quantity
	"t":109100866,                // Trade Id
	"i":8886774,                  // Order Id
}
*/

type OrderTradeLiteUpdateEvent struct {
	EventBase
	Symbol                  string           `json:"s,case:strict"`
	Transaction             int64            `json:"T,case:strict"`
	ClientOrderID           string           `json:"c,case:strict"`
	Side                    string           `json:"S,case:strict"`
	OriginalQuantity        fixedpoint.Value `json:"q,case:strict"`
	OriginalPrice           fixedpoint.Value `json:"p,case:strict"`
	IsMaker                 bool             `json:"m,case:strict"`
	LastFilledPrice         fixedpoint.Value `json:"L,case:strict"`
	OrderLastFilledQuantity fixedpoint.Value `json:"l,case:strict"`
	TradeID                 int64            `json:"t,case:strict"`
	OrderID                 int64            `json:"i,case:strict"`
}

/*
	{
	  "e":"ALGO_UPDATE",  // Event Type
	  "T":1750515742297,  // Transaction Time
	  "E":1750515742303,  // Event Time
	  "o":{
	    "caid":"Q5xaq5EGKgXXa0fD7fs0Ip",  // Client Algo Id
	    "aid":2148719,  // Algo Id
	    "at":"CONDITIONAL",  // Algo Type
	    "o":"TAKE_PROFIT",  //Order Type
	    "s":"BNBUSDT",  //Symbol
	    "S":"SELL",  //Side
	    "ps":"BOTH",  //Position Side
	    "f":"GTC",  //Time in force
	    "q":"0.01",  //quantity
	    "X":"CANCELED",  //Algo status
	    "ai":"",  // order id
	    "ap": "0.00000", // avg fill price in matching engine, only display when order is triggered and placed in matching engine
	    "aq": "0.00000", // execuated quantity in matching engine, only display when order is triggered and placed in matching engine
	    "act": "0", // actual order type in matching engine, only display when order is triggered and placed in matching engine
	    "tp":"750",  //Trigger price
	    "p":"750", //Order Price
	    "V":"EXPIRE_MAKER",  //STP mode
	    "wt":"CONTRACT_PRICE", //Working type
	    "pm":"NONE",  // Price match mode
	    "cp":false,  //If Close-All
	    "pP":false, //If price protection is turned on
	    "R":false,  // Is this reduce only
	    "tt":0,  //Trigger time
	    "gtd":0,  // good till time for GTD time in force
	    "rm": "Reduce Only reject"  // algo order failed reason
	  }
	}
*/
type AlgoOrderUpdateEvent struct {
	EventBase

	TransactionTime types.MillisecondTimestamp `json:"T,case:strict"`
	AlgoOrder       AlgoOrder                  `json:"o,case:strict"`
}

type AlgoOrder struct {
	ClientAlgoId     string           `json:"caid"`
	AlgoId           int              `json:"aid"`
	AlgoType         string           `json:"at,case:strict"`
	OrderType        string           `json:"o,case:strict"`
	Symbol           string           `json:"s,case:strict"`
	Side             string           `json:"S,case:strict"`
	PositionSide     string           `json:"ps,case:strict"`
	TimeInForce      string           `json:"f,case:strict"`
	Quantity         fixedpoint.Value `json:"q,case:strict"`
	Price            fixedpoint.Value `json:"p,case:strict"`
	TriggerPrice     fixedpoint.Value `json:"tp,case:strict"`
	StopPrice        fixedpoint.Value `json:"sp,case:strict"`
	Status           string           `json:"X,case:strict"`
	OrderId          string           `json:"ai,case:strict"`
	AvgFillPrice     fixedpoint.Value `json:"ap,case:strict"`
	ExecutedQuantity fixedpoint.Value `json:"aq,case:strict"`
	ActualOrderType  string           `json:"act"`
	STPMode          string           `json:"V,case:strict"`
	WorkingType      string           `json:"wt,case:strict"`
	PriceMatchMode   string           `json:"pm,case:strict"`
	CloseAll         bool             `json:"cp,case:strict"`
	PriceProtection  bool             `json:"pP,case:strict"`
	TriggerTime      int64            `json:"tt,case:strict"`
	GoodTillTime     int64            `json:"gtd"`
	ReduceOnly       bool             `json:"R,case:strict"`
	FailedReason     string           `json:"rm,case:strict"`
}

func (e *AlgoOrderUpdateEvent) OrderFutures(isFutures, isMargin, isIsolated bool) (*types.Order, error) {
	switch e.AlgoOrder.Status {
	case "NEW", "CANCELED", "EXPIRED", "REJECTED", "TRIGGERING", "TRIGGERED", "FINISHED":
	default:
		return nil, errors.New("algo update event type is not for futures order")
	}

	var actualOrderId uint64
	if e.AlgoOrder.OrderId != "" {
		actualOrderId, _ = strconv.ParseUint(e.AlgoOrder.OrderId, 10, 64)
	}

	return &types.Order{
		Exchange: types.ExchangeBinance,
		SubmitOrder: types.SubmitOrder{
			Symbol:        e.AlgoOrder.Symbol,
			ClientOrderID: e.AlgoOrder.ClientAlgoId,
			Side:          toGlobalFuturesSideType(futures.SideType(e.AlgoOrder.Side)),
			Type:          toGlobalFuturesOrderType(futures.AlgoOrderType(e.AlgoOrder.OrderType)),
			Quantity:      e.AlgoOrder.Quantity,
			Price:         e.AlgoOrder.Price,
			StopPrice:     e.AlgoOrder.TriggerPrice,
			TimeInForce:   types.TimeInForce(e.AlgoOrder.TimeInForce),
		},
		OrderID:          uint64(e.AlgoOrder.AlgoId),
		ActualOrderId:    actualOrderId,
		Status:           toGlobalFuturesOrderStatus(futures.OrderStatusType(e.AlgoOrder.Status)),
		ExecutedQuantity: e.AlgoOrder.ExecutedQuantity,
		UpdateTime:       types.Time(e.TransactionTime.Time()),
		IsFutures:        isFutures,
		IsMargin:         isMargin,
		IsIsolated:       isIsolated,
	}, nil
}
