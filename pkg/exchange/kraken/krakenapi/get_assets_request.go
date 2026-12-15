package krakenapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

//go:generate -command GetRequest requestgen -method GET -responseType .APIResponse -responseDataField Result

// Asset is an entry of /public/Assets, keyed by the asset name: the internal name (XXBT, ZUSD)
// by default, or the display name (BTC, USD) with AssetVersionDisplay. AltName is the same in
// both (XBT, USD), which is what joins the two namings.
type Asset struct {
	AssetClass      string           `json:"aclass"`
	AltName         string           `json:"altname"`
	Decimals        int              `json:"decimals"`
	DisplayDecimals int              `json:"display_decimals"`
	CollateralValue fixedpoint.Value `json:"collateral_value"`
	Status          string           `json:"status"`
	MarginRate      fixedpoint.Value `json:"margin_rate"`
}

//go:generate GetRequest -url "/0/public/Assets" -type GetAssetsRequest -responseDataType .AssetMap -rateLimiter 1+1/1s
type GetAssetsRequest struct {
	client requestgen.APIClient

	// asset is a comma delimited list of assets, all assets when omitted.
	asset *string `param:"asset"`

	assetClass *string `param:"aclass"`

	assetVersion *AssetVersion `param:"assetVersion"`
}

func (c *RestClient) NewGetAssetsRequest() *GetAssetsRequest {
	return &GetAssetsRequest{client: c}
}

// AssetMap is keyed by the asset name.
type AssetMap map[string]Asset
