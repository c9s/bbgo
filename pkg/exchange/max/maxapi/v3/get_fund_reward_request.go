package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

//go:generate GetRequest -url "/api/v3/fund_transactions/reward" -type GetFundRewardRequest -responseType .FundReward
type GetFundRewardRequest struct {
	client requestgen.AuthenticatedAPIClient

	sn string `param:"sn,required"`
}

func (c *Client) NewGetFundRewardRequest(sn string) *GetFundRewardRequest {
	return &GetFundRewardRequest{client: c, sn: sn}
}
