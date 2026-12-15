package krakenapi

import (
	"github.com/c9s/requestgen"
)

//go:generate -command PostRequest requestgen -method POST -responseType .APIResponse -responseDataField Result

type OpenOrdersResponse struct {
	Open   OrderMap `json:"open"`
	Cursor *Cursor  `json:"cursor"`
}

// GetOpenOrdersRequest queries the open orders of all pairs; there is no pair filter.
//
//go:generate PostRequest -url "/0/private/OpenOrders" -type GetOpenOrdersRequest -responseDataType .OpenOrdersResponse
type GetOpenOrdersRequest struct {
	client requestgen.AuthenticatedAPIClient

	trades        *bool   `param:"trades"`
	userRef       *int64  `param:"userref"`
	clientOrderID *string `param:"cl_ord_id"`

	withCursor *bool   `param:"with_cursor"`
	limit      *int    `param:"limit"`
	cursor     *string `param:"cursor"`
}

func (c *RestClient) NewGetOpenOrdersRequest() *GetOpenOrdersRequest {
	return &GetOpenOrdersRequest{client: c}
}
