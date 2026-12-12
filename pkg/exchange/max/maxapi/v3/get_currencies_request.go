package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

//go:generate GetRequest -url "/api/v3/currencies" -type GetCurrenciesRequest -responseType []Currency
type GetCurrenciesRequest struct {
	client requestgen.APIClient
}

func (c *Client) NewGetCurrenciesRequest() *GetCurrenciesRequest {
	return &GetCurrenciesRequest{client: c}
}
