package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

//go:generate GetRequest -url "/api/v3/fund_transactions/transfer" -type GetFundTransferRequest -responseType .FundTransfer
type GetFundTransferRequest struct {
	client requestgen.AuthenticatedAPIClient

	sn string `param:"sn,required"`
}

func (c *Client) NewGetFundTransferRequest(sn string) *GetFundTransferRequest {
	return &GetFundTransferRequest{client: c, sn: sn}
}
