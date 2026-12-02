package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

// TWDWithdrawalRequest withdraws TWD to the verified bank account.
// The API token needs an IP whitelist.
//
//go:generate PostRequest -url "/api/v3/withdrawal/twd" -type TWDWithdrawalRequest -responseType .Withdrawal
type TWDWithdrawalRequest struct {
	client requestgen.AuthenticatedAPIClient

	amount string `param:"amount,required"`
}

func (c *Client) NewTWDWithdrawalRequest(amount string) *TWDWithdrawalRequest {
	return &TWDWithdrawalRequest{client: c, amount: amount}
}
