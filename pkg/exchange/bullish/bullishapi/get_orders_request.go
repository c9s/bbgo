package bullishapi

import (
	"time"

	"github.com/c9s/requestgen"
)

// GetOrdersRequest returns the orders of the last 24 hours.
//
//go:generate requestgen -method GET -url "/trading-api/v2/orders" -type GetOrdersRequest -responseType .OrderPage
type GetOrdersRequest struct {
	client requestgen.AuthenticatedAPIClient

	tradingAccountID string       `param:"tradingAccountId,query,required"`
	symbol           *string      `param:"symbol,query"`
	status           *OrderStatus `param:"status,query"`
	side             *Side        `param:"side,query"`
	clientOrderID    *string      `param:"clientOrderId,query"`

	pageSize *PageSize `param:"_pageSize,query"`
	nextPage *string   `param:"_nextPage,query"`
	metaData bool      `param:"_metaData,query"`
}

func (c *RestClient) NewGetOrdersRequest(tradingAccountID string) *GetOrdersRequest {
	return &GetOrdersRequest{client: c, tradingAccountID: tradingAccountID, metaData: true}
}

// GetOrderHistoryRequest returns the orders created within a window of at most 7 days, over
// the last 90 days.
//
//go:generate requestgen -method GET -url "/trading-api/v2/history/orders" -type GetOrderHistoryRequest -responseType .OrderPage
type GetOrderHistoryRequest struct {
	client requestgen.AuthenticatedAPIClient

	tradingAccountID string       `param:"tradingAccountId,query,required"`
	symbol           *string      `param:"symbol,query"`
	status           *OrderStatus `param:"status,query"`
	side             *Side        `param:"side,query"`
	orderID          *string      `param:"orderId,query"`
	clientOrderID    *string      `param:"clientOrderId,query"`
	since            *string      `param:"createdAtDatetime[gte],query"`
	until            *string      `param:"createdAtDatetime[lte],query"`

	pageSize *PageSize `param:"_pageSize,query"`
	nextPage *string   `param:"_nextPage,query"`
	metaData bool      `param:"_metaData,query"`
}

func (c *RestClient) NewGetOrderHistoryRequest(tradingAccountID string) *GetOrderHistoryRequest {
	return &GetOrderHistoryRequest{client: c, tradingAccountID: tradingAccountID, metaData: true}
}

// TimeRange selects the orders created within [start, end].
func (r *GetOrderHistoryRequest) TimeRange(start, end time.Time) *GetOrderHistoryRequest {
	since, until := FormatDatetime(start), FormatDatetime(end)
	r.since, r.until = &since, &until
	return r
}

//go:generate requestgen -method GET -url "/trading-api/v2/orders/:orderID" -type GetOrderRequest -responseType .Order
type GetOrderRequest struct {
	client requestgen.AuthenticatedAPIClient

	orderID          string `param:"orderID,slug,required"`
	tradingAccountID string `param:"tradingAccountId,query,required"`
}

func (c *RestClient) NewGetOrderRequest(tradingAccountID, orderID string) *GetOrderRequest {
	return &GetOrderRequest{client: c, tradingAccountID: tradingAccountID, orderID: orderID}
}

//go:generate requestgen -method GET -url "/trading-api/v2/orders/client-order-id/:clientOrderID" -type GetOrderByClientOrderIDRequest -responseType .Order
type GetOrderByClientOrderIDRequest struct {
	client requestgen.AuthenticatedAPIClient

	clientOrderID    string `param:"clientOrderID,slug,required"`
	tradingAccountID string `param:"tradingAccountId,query,required"`
}

func (c *RestClient) NewGetOrderByClientOrderIDRequest(tradingAccountID, clientOrderID string) *GetOrderByClientOrderIDRequest {
	return &GetOrderByClientOrderIDRequest{client: c, tradingAccountID: tradingAccountID, clientOrderID: clientOrderID}
}
