package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

//go:generate GetRequest -url "/api/v3/convert" -type GetConvertRequest -responseType .ConvertOrder
type GetConvertRequest struct {
	client requestgen.AuthenticatedAPIClient

	sn string `param:"sn,required"`
}

func (c *Client) NewGetConvertRequest(sn string) *GetConvertRequest {
	return &GetConvertRequest{client: c, sn: sn}
}
