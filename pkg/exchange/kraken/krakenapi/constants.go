package krakenapi

// AssetVersion selects the naming of assets and pairs in responses. Omitted, the responses use
// Kraken's internal names (XXBT, ZUSD, XXBTZUSD). AssetVersionDisplay switches them to the
// display names (BTC, USD, BTC/USD), which are also the names WebSocket v2 uses.
//
// Only the public market data endpoints and Balance accept it; the order and trade endpoints
// always answer with the internal or the alternate names.
type AssetVersion int

const AssetVersionDisplay AssetVersion = 1

// Side is the order direction, "type" in the order objects.
type Side string

const (
	SideBuy  Side = "buy"
	SideSell Side = "sell"
)

// OrderType is the execution model of an order, "ordertype" in the order objects.
type OrderType string

const (
	OrderTypeMarket            OrderType = "market"
	OrderTypeLimit             OrderType = "limit"
	OrderTypeIceberg           OrderType = "iceberg"
	OrderTypeStopLoss          OrderType = "stop-loss"
	OrderTypeTakeProfit        OrderType = "take-profit"
	OrderTypeStopLossLimit     OrderType = "stop-loss-limit"
	OrderTypeTakeProfitLimit   OrderType = "take-profit-limit"
	OrderTypeTrailingStop      OrderType = "trailing-stop"
	OrderTypeTrailingStopLimit OrderType = "trailing-stop-limit"
	OrderTypeSettlePosition    OrderType = "settle-position"
)

// OrderStatus is the status of an order.
type OrderStatus string

const (
	OrderStatusPending  OrderStatus = "pending"
	OrderStatusOpen     OrderStatus = "open"
	OrderStatusClosed   OrderStatus = "closed"
	OrderStatusCanceled OrderStatus = "canceled"
	OrderStatusExpired  OrderStatus = "expired"
)

// TimeInForce is sent upper case ("timeinforce" on AddOrder) but returned lower case
// ("time_in_force" in the order objects), so the two directions have separate types.
type TimeInForce string

const (
	TimeInForceGTC TimeInForce = "GTC"
	TimeInForceIOC TimeInForce = "IOC"
	TimeInForceGTD TimeInForce = "GTD"
	TimeInForceFOK TimeInForce = "FOK"
)

// OrderFlagPost is the post-only order flag of the comma-delimited "oflags" field.
const OrderFlagPost = "post"

// ClosedOrdersTime selects which time field the start and end of ClosedOrders filter on.
type ClosedOrdersTime string

const (
	ClosedOrdersTimeOpen  ClosedOrdersTime = "open"
	ClosedOrdersTimeClose ClosedOrdersTime = "close"
	ClosedOrdersTimeBoth  ClosedOrdersTime = "both"
)

// OHLCInterval is the candle interval in minutes.
type OHLCInterval int

const (
	OHLCInterval1m  OHLCInterval = 1
	OHLCInterval5m  OHLCInterval = 5
	OHLCInterval15m OHLCInterval = 15
	OHLCInterval30m OHLCInterval = 30
	OHLCInterval1h  OHLCInterval = 60
	OHLCInterval4h  OHLCInterval = 240
	OHLCInterval1d  OHLCInterval = 1440
	OHLCInterval1w  OHLCInterval = 10080
	OHLCInterval15d OHLCInterval = 21600
)

// Error messages that the adapter has to tell apart.
const (
	ErrUnknownOrder      = "EOrder:Unknown order"
	ErrInvalidNonce      = "EAPI:Invalid nonce"
	ErrRateLimitExceeded = "EAPI:Rate limit exceeded"
)
