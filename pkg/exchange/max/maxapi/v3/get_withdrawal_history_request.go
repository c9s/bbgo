package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"time"

	"github.com/c9s/requestgen"
)

//go:generate GetRequest -url "/api/v3/withdrawals" -type GetWithdrawalHistoryRequest -responseType []Withdrawal
type GetWithdrawalHistoryRequest struct {
	client requestgen.AuthenticatedAPIClient

	currency  *string        `param:"currency"`
	state     *WithdrawState `param:"state"`
	timestamp *time.Time     `param:"timestamp,milliseconds"` // milli-seconds

	// order could be desc or asc
	order *string `param:"order"`
	// limit's default = 50
	limit *int `param:"limit"`
}

func (c *Client) NewGetWithdrawalHistoryRequest() *GetWithdrawalHistoryRequest {
	return &GetWithdrawalHistoryRequest{
		client: c,
	}
}
