package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import "github.com/c9s/requestgen"

// CancelOrderRequest cancels one order by id or client order id.
//
// The server responds with {"success":true}, not with the order, so the Order
// returned by Do is always empty; query the order to see its final state.
//
//go:generate DeleteRequest -url "/api/v3/order" -type CancelOrderRequest -responseType .Order
type CancelOrderRequest struct {
	client requestgen.AuthenticatedAPIClient

	id            *uint64 `param:"id"`
	clientOrderID *string `param:"client_oid"`
}

func (c *Client) NewCancelOrderRequest() *CancelOrderRequest {
	return &CancelOrderRequest{client: c}
}
