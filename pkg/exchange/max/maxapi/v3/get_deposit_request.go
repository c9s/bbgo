package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

//go:generate GetRequest -url "/api/v3/deposit" -type GetDepositRequest -responseType .Deposit
type GetDepositRequest struct {
	client requestgen.AuthenticatedAPIClient

	// set one of txID and uuid
	txID *string `param:"txid"`
	uuid *string `param:"uuid"`
}

func (c *Client) NewGetDepositRequest() *GetDepositRequest {
	return &GetDepositRequest{client: c}
}
