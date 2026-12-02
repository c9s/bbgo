package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

//go:generate GetRequest -url "/api/v3/wallet/m/liquidation" -type GetMarginLiquidationRequest -responseType .LiquidationDetail
type GetMarginLiquidationRequest struct {
	client requestgen.AuthenticatedAPIClient

	sn string `param:"sn,required"`
}

func (c *Client) NewGetMarginLiquidationRequest(sn string) *GetMarginLiquidationRequest {
	return &GetMarginLiquidationRequest{client: c, sn: sn}
}
