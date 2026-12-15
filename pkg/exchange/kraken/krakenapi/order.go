package krakenapi

import (
	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// OrderDescription is the "descr" object of an order.
type OrderDescription struct {
	// Pair is the asset pair. The docs do not say which naming it uses; in practice it is the
	// alternate name (XBTUSD), so the adapter has to resolve it against all the pair names.
	Pair      string           `json:"pair"`
	Side      Side             `json:"type"`
	OrderType OrderType        `json:"ordertype"`
	Price     fixedpoint.Value `json:"price"`
	Price2    fixedpoint.Value `json:"price2"`
	Leverage  string           `json:"leverage"`

	// Order is a human readable description, e.g. "buy 1.25000000 XBTUSD @ limit 37500.0".
	Order string `json:"order"`

	Close      string `json:"close"`
	AssetClass string `json:"aclass"`
}

// Order is the order object shared by OpenOrders, ClosedOrders and QueryOrders. Those
// endpoints key it by the order id (txid), which the object itself does not carry: TxID is
// filled in from the key by the adapter.
type Order struct {
	TxID string `json:"-"`

	RefID         string           `json:"refid"`
	UserRef       *int64           `json:"userref"`
	ClientOrderID string           `json:"cl_ord_id"`
	Status        OrderStatus      `json:"status"`
	OpenTime      UnixTime         `json:"opentm"`
	StartTime     UnixTime         `json:"starttm"`
	ExpireTime    UnixTime         `json:"expiretm"`
	CloseTime     UnixTime         `json:"closetm"`
	Description   OrderDescription `json:"descr"`

	// TimeInForce is lower case here (gtc, ioc, gtd, fok), unlike the AddOrder parameter.
	TimeInForce string `json:"time_in_force"`

	Volume         fixedpoint.Value `json:"vol"`
	VolumeExecuted fixedpoint.Value `json:"vol_exec"`

	// Cost and Fee are in the quote currency.
	Cost fixedpoint.Value `json:"cost"`
	Fee  fixedpoint.Value `json:"fee"`

	// Price is the average executed price.
	Price      fixedpoint.Value `json:"price"`
	StopPrice  fixedpoint.Value `json:"stopprice"`
	LimitPrice fixedpoint.Value `json:"limitprice"`

	// Misc is a comma delimited list, e.g. "stopped,touched".
	Misc string `json:"misc"`

	// OrderFlags is a comma delimited list, e.g. "post,fciq".
	OrderFlags string `json:"oflags"`

	// Trades holds the ids of the order's trades, only when requested with trades=true.
	Trades []string `json:"trades"`

	// Reason is additional info on the status, closed orders only.
	Reason string `json:"reason"`
}

// OrderMap is keyed by the order id (txid).
type OrderMap map[string]Order

// Orders returns the orders with TxID filled in from the keys.
func (m OrderMap) Orders() []Order {
	orders := make([]Order, 0, len(m))
	for txID, o := range m {
		o.TxID = txID
		orders = append(orders, o)
	}

	return orders
}

// Cursor is the pagination cursor of the endpoints called with with_cursor=true. It is only
// present when there are more results.
type Cursor struct {
	Next string `json:"next"`
}
