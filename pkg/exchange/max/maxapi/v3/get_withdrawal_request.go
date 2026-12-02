package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

//go:generate GetRequest -url "/api/v3/withdrawal" -type GetWithdrawalRequest -responseType .Withdrawal
type GetWithdrawalRequest struct {
	client requestgen.AuthenticatedAPIClient

	uuid string `param:"uuid,required"`
}

func (c *Client) NewGetWithdrawalRequest(uuid string) *GetWithdrawalRequest {
	return &GetWithdrawalRequest{client: c, uuid: uuid}
}
