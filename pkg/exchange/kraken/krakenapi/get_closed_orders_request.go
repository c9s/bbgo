package krakenapi

import (
	"github.com/c9s/requestgen"
)

//go:generate -command PostRequest requestgen -method POST -responseType .APIResponse -responseDataField Result

type ClosedOrdersResponse struct {
	Closed OrderMap `json:"closed"`
	Cursor *Cursor  `json:"cursor"`
}

// GetClosedOrdersRequest queries the closed orders of all pairs, at most 50 per page; there is
// no pair filter.
//
// start is exclusive and end inclusive. The offset pagination (ofs) is deprecated, so only the
// cursor pagination is modelled.
//
//go:generate PostRequest -url "/0/private/ClosedOrders" -type GetClosedOrdersRequest -responseDataType .ClosedOrdersResponse
type GetClosedOrdersRequest struct {
	client requestgen.AuthenticatedAPIClient

	trades        *bool   `param:"trades"`
	userRef       *int64  `param:"userref"`
	clientOrderID *string `param:"cl_ord_id"`

	// start and end are unix timestamps in seconds. They are int64 rather than time.Time with
	// the seconds tag, which requestgen would send as a JSON string; the API types them as
	// integers.
	start *int64 `param:"start"`
	end   *int64 `param:"end"`

	closeTime *ClosedOrdersTime `param:"closetime"`

	withCursor *bool   `param:"with_cursor"`
	cursor     *string `param:"cursor"`
}

func (c *RestClient) NewGetClosedOrdersRequest() *GetClosedOrdersRequest {
	return &GetClosedOrdersRequest{client: c}
}
