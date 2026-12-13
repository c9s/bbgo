package krakenapi

import (
	"github.com/c9s/requestgen"
)

//go:generate -command PostRequest requestgen -method POST -responseType .APIResponse -responseDataField Result

type AddOrderResponse struct {
	Description struct {
		Order string `json:"order"`
		Close string `json:"close"`
	} `json:"descr"`

	// TxID holds the order id, a single one for a plain order.
	TxID []string `json:"txid"`
}

// AddOrderRequest places an order.
//
// Only the fields a spot strategy needs are modelled; margin, conditional close, trigger and
// scheduling fields are left out.
//
//go:generate PostRequest -url "/0/private/AddOrder" -type AddOrderRequest -responseDataType .AddOrderResponse
type AddOrderRequest struct {
	client requestgen.AuthenticatedAPIClient

	// pair is the pair id or the alternate name.
	pair string `param:"pair,required"`

	side      Side      `param:"type,required"`
	orderType OrderType `param:"ordertype,required"`

	// volume is the order quantity in the base asset.
	volume string `param:"volume,required"`

	// price is the limit price of limit and iceberg orders, and the trigger price of the stop
	// and take profit orders.
	price *string `param:"price"`

	// price2 is the limit price of the stop-loss-limit and take-profit-limit orders.
	price2 *string `param:"price2"`

	// clientOrderID is an alphanumeric client order id, unique among the open orders. It is
	// mutually exclusive with userref.
	clientOrderID *string `param:"cl_ord_id"`

	userRef *int64 `param:"userref"`

	// orderFlags is a comma delimited list of order flags, e.g. OrderFlagPost.
	orderFlags *string `param:"oflags"`

	timeInForce *TimeInForce `param:"timeinforce"`

	// validate validates the order without sending it to the matching engine.
	validate *bool `param:"validate"`
}

func (c *RestClient) NewAddOrderRequest() *AddOrderRequest {
	return &AddOrderRequest{client: c}
}
