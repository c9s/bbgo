package bullishapi

type MarketType string

const (
	MarketTypeSpot        MarketType = "SPOT"
	MarketTypePerpetual   MarketType = "PERPETUAL"
	MarketTypeDatedFuture MarketType = "DATED_FUTURE"
	MarketTypeOption      MarketType = "OPTION"
)

type Side string

const (
	SideBuy  Side = "BUY"
	SideSell Side = "SELL"
)

// OrderType is the order type of a create order command.
type OrderType string

const (
	OrderTypeLimit     OrderType = "LIMIT"
	OrderTypeMarket    OrderType = "MARKET"
	OrderTypeStopLimit OrderType = "STOP_LIMIT"
	OrderTypePostOnly  OrderType = "POST_ONLY"
)

// OrderTypeName is the order type in order responses, which names the limit and market types
// differently from the create order command.
type OrderTypeName string

const (
	OrderTypeNameLimit     OrderTypeName = "LMT"
	OrderTypeNameMarket    OrderTypeName = "MKT"
	OrderTypeNameStopLimit OrderTypeName = "STOP_LIMIT"
	OrderTypeNamePostOnly  OrderTypeName = "POST_ONLY"
)

type TimeInForce string

const (
	TimeInForceGTC TimeInForce = "GTC"
	TimeInForceFOK TimeInForce = "FOK"
	TimeInForceIOC TimeInForce = "IOC"

	// TimeInForceGTX (good till crossing) is for auction orders only.
	TimeInForceGTX TimeInForce = "GTX"
)

type OrderStatus string

const (
	OrderStatusOpen      OrderStatus = "OPEN"
	OrderStatusClosed    OrderStatus = "CLOSED"
	OrderStatusCancelled OrderStatus = "CANCELLED"
	OrderStatusRejected  OrderStatus = "REJECTED"
)

// CommandType names the command of an order or /v2/command request.
type CommandType string

const (
	CommandTypeCreateOrder             CommandType = "V3CreateOrder"
	CommandTypeCancelOrder             CommandType = "V3CancelOrder"
	CommandTypeCancelAllOrders         CommandType = "V1CancelAllOrders"
	CommandTypeCancelAllOrdersByMarket CommandType = "V1CancelAllOrdersByMarket"
	CommandTypeAmendOrder              CommandType = "V1AmendOrder"
)

// TimeBucket is the candle interval.
type TimeBucket string

const (
	TimeBucket1m  TimeBucket = "1m"
	TimeBucket5m  TimeBucket = "5m"
	TimeBucket30m TimeBucket = "30m"
	TimeBucket1h  TimeBucket = "1h"
	TimeBucket6h  TimeBucket = "6h"
	TimeBucket12h TimeBucket = "12h"
	TimeBucket1d  TimeBucket = "1d"
)

// PageSize is a page size the paginated endpoints accept; any other is rejected.
type PageSize int

const (
	PageSize5   PageSize = 5
	PageSize25  PageSize = 25
	PageSize50  PageSize = 50
	PageSize100 PageSize = 100
)
