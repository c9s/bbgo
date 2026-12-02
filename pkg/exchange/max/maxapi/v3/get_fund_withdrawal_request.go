package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

//go:generate GetRequest -url "/api/v3/fund_transactions/withdrawal" -type GetFundWithdrawalRequest -responseType .FundWithdrawal
type GetFundWithdrawalRequest struct {
	client requestgen.AuthenticatedAPIClient

	sn string `param:"sn,required"`
}

func (c *Client) NewGetFundWithdrawalRequest(sn string) *GetFundWithdrawalRequest {
	return &GetFundWithdrawalRequest{client: c, sn: sn}
}
