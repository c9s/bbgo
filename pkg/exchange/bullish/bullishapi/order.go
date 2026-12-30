package bullishapi

import (
	"encoding/json"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// Order is an order, from REST and from the orders WebSocket topic.
type Order struct {
	OrderID       string        `json:"orderId"`
	ClientOrderID string        `json:"clientOrderId"`
	Symbol        string        `json:"symbol"`
	Side          Side          `json:"side"`
	Type          OrderTypeName `json:"type"`
	TimeInForce   TimeInForce   `json:"timeInForce"`
	Status        OrderStatus   `json:"status"`

	StatusReason     string     `json:"statusReason"`
	StatusReasonCode ReasonCode `json:"statusReasonCode"`

	Price            fixedpoint.Value `json:"price"`
	StopPrice        fixedpoint.Value `json:"stopPrice"`
	AverageFillPrice fixedpoint.Value `json:"averageFillPrice"`
	Quantity         fixedpoint.Value `json:"quantity"`
	QuantityFilled   fixedpoint.Value `json:"quantityFilled"`
	QuoteAmount      fixedpoint.Value `json:"quoteAmount"`

	// BaseFeeRate and QuoteFeeRate are the fee rates the order is charged at, not amounts: the
	// spec describes the order's baseFee and quoteFee as the "fee rate that will be charged
	// upon trade execution", and a live order reads 0.00005 on the side it pays in and 0 on
	// the other. A rejected order reads -1. The fee amounts are on the trades.
	BaseFeeRate  fixedpoint.Value `json:"baseFee"`
	QuoteFeeRate fixedpoint.Value `json:"quoteFee"`

	AllowBorrow   bool `json:"allowBorrow"`
	IsLiquidation bool `json:"isLiquidation"`

	CreatedAtTimestamp types.MillisecondTimestamp `json:"createdAtTimestamp"`
}

// UnmarshalJSON also accepts the older field names of the WebSocket order payload, which says
// handle for clientOrderId and margin for allowBorrow.
func (o *Order) UnmarshalJSON(data []byte) error {
	type order Order
	var v struct {
		order
		Handle *string `json:"handle"`
		Margin *bool   `json:"margin"`
	}

	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}

	*o = Order(v.order)
	if o.ClientOrderID == "" && v.Handle != nil {
		o.ClientOrderID = *v.Handle
	}

	if v.Margin != nil && !o.AllowBorrow {
		o.AllowBorrow = *v.Margin
	}

	return nil
}

type OrderPage struct {
	Data  []Order `json:"data"`
	Links Links   `json:"links"`
}

// Trade is a trade of the trading account, from REST and from the trades WebSocket topic.
type Trade struct {
	TradeID       string `json:"tradeId"`
	OrderID       string `json:"orderId"`
	ClientOrderID string `json:"clientOrderId"`
	Symbol        string `json:"symbol"`
	Side          Side   `json:"side"`
	IsTaker       bool   `json:"isTaker"`

	Price       fixedpoint.Value `json:"price"`
	Quantity    fixedpoint.Value `json:"quantity"`
	QuoteAmount fixedpoint.Value `json:"quoteAmount"`
	BaseFee     fixedpoint.Value `json:"baseFee"`
	QuoteFee    fixedpoint.Value `json:"quoteFee"`

	TradeRebateAmount      fixedpoint.Value `json:"tradeRebateAmount"`
	TradeRebateAssetSymbol string           `json:"tradeRebateAssetSymbol"`

	CreatedAtTimestamp types.MillisecondTimestamp `json:"createdAtTimestamp"`
}

// UnmarshalJSON also accepts handle, the older name of clientOrderId.
func (t *Trade) UnmarshalJSON(data []byte) error {
	type trade Trade
	var v struct {
		trade
		Handle *string `json:"handle"`
	}

	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}

	*t = Trade(v.trade)
	if t.ClientOrderID == "" && v.Handle != nil {
		t.ClientOrderID = *v.Handle
	}

	return nil
}

type TradePage struct {
	Data  []Trade `json:"data"`
	Links Links   `json:"links"`
}

// ReasonCode is a status reason code, a string in REST responses and a number on the
// WebSocket.
type ReasonCode string

func (c *ReasonCode) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*c = ""
		return nil
	}

	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*c = ReasonCode(s)
		return nil
	}

	var n json.Number
	if err := json.Unmarshal(data, &n); err != nil {
		return err
	}

	*c = ReasonCode(n.String())
	return nil
}
