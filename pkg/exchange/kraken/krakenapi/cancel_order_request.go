package krakenapi

import (
	"github.com/c9s/requestgen"
)

//go:generate -command PostRequest requestgen -method POST -responseType .APIResponse -responseDataField Result

type CancelOrderResponse struct {
	// Count is the number of orders cancelled.
	Count int `json:"count"`

	// Pending is true when the cancellation is still pending.
	Pending bool `json:"pending"`
}

// CancelOrderRequest cancels an order by its order id (txid) or its client order id.
//
//go:generate PostRequest -url "/0/private/CancelOrder" -type CancelOrderRequest -responseDataType .CancelOrderResponse
type CancelOrderRequest struct {
	client requestgen.AuthenticatedAPIClient

	txID          *string `param:"txid"`
	clientOrderID *string `param:"cl_ord_id"`
}

func (c *RestClient) NewCancelOrderRequest() *CancelOrderRequest {
	return &CancelOrderRequest{client: c}
}

// CancelAllOrdersRequest cancels every open order of the account, on all pairs.
//
//go:generate PostRequest -url "/0/private/CancelAll" -type CancelAllOrdersRequest -responseDataType .CancelOrderResponse
type CancelAllOrdersRequest struct {
	client requestgen.AuthenticatedAPIClient
}

func (c *RestClient) NewCancelAllOrdersRequest() *CancelAllOrdersRequest {
	return &CancelAllOrdersRequest{client: c}
}
