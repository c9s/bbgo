package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// IndexPriceMap maps a market id to its latest index price.
type IndexPriceMap map[string]fixedpoint.Value

//go:generate GetRequest -url "/api/v3/wallet/m/index_prices" -type GetMarginIndexPricesRequest -responseType .IndexPriceMap
type GetMarginIndexPricesRequest struct {
	client requestgen.APIClient
}

func (c *Client) NewGetMarginIndexPricesRequest() *GetMarginIndexPricesRequest {
	return &GetMarginIndexPricesRequest{client: c}
}
