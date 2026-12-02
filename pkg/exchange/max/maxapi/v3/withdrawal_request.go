package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

//go:generate PostRequest -url "/api/v3/withdrawal" -type WithdrawalRequest -responseType .Withdrawal
type WithdrawalRequest struct {
	client requestgen.AuthenticatedAPIClient

	addressUUID string  `param:"withdraw_address_uuid,required"`
	currency    string  `param:"currency,required"`
	amount      float64 `param:"amount"`
}

func (c *Client) NewWithdrawalRequest() *WithdrawalRequest {
	return &WithdrawalRequest{client: c}
}
