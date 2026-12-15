package krakenapi

import (
	"github.com/c9s/requestgen"
)

//go:generate -command GetRequest requestgen -method GET -responseType .APIResponse -responseDataField Result

type Depth struct {
	Asks []PriceLevel `json:"asks"`
	Bids []PriceLevel `json:"bids"`
}

//go:generate GetRequest -url "/0/public/Depth" -type GetDepthRequest -responseDataType .DepthMap -rateLimiter 1+1/1s
type GetDepthRequest struct {
	client requestgen.APIClient

	pair string `param:"pair,required"`

	// count is the maximum number of asks and bids, 1 to 500.
	count *int `param:"count"`

	assetVersion *AssetVersion `param:"assetVersion"`
}

func (c *RestClient) NewGetDepthRequest(pair string) *GetDepthRequest {
	return &GetDepthRequest{client: c, pair: pair}
}

// DepthMap is keyed by the pair name.
type DepthMap map[string]Depth
