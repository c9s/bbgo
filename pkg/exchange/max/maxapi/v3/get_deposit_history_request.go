package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"time"

	"github.com/c9s/requestgen"
)

//go:generate GetRequest -url "/api/v3/deposits" -type GetDepositHistoryRequest -responseType []Deposit
type GetDepositHistoryRequest struct {
	client requestgen.AuthenticatedAPIClient

	currency  *string    `param:"currency"`
	timestamp *time.Time `param:"timestamp,milliseconds"`

	order *string `param:"order"`
	limit *int    `param:"limit"`
}

func (c *Client) NewGetDepositHistoryRequest() *GetDepositHistoryRequest {
	return &GetDepositHistoryRequest{
		client: c,
	}
}
