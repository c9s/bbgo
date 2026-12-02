package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"time"

	"github.com/c9s/requestgen"
)

//go:generate GetRequest -url "/api/v3/internal_transfers" -type GetInternalTransferHistoryRequest -responseType []InternalTransfer
type GetInternalTransferHistoryRequest struct {
	client requestgen.AuthenticatedAPIClient

	side     InternalTransferSide `param:"side,required"`
	currency *string              `param:"currency"`

	// timestamp: records created at or before it (desc) or at or after it (asc).
	timestamp *time.Time `param:"timestamp,milliseconds"`

	// order is asc or desc (default) by creation time.
	order *string `param:"order" validValues:"asc,desc"`

	// limit is 1~1000, 50 by default.
	limit *int `param:"limit"`
}

func (c *Client) NewGetInternalTransferHistoryRequest(side InternalTransferSide) *GetInternalTransferHistoryRequest {
	return &GetInternalTransferHistoryRequest{client: c, side: side}
}
