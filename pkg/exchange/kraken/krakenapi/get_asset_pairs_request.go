package krakenapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

//go:generate -command GetRequest requestgen -method GET -responseType .APIResponse -responseDataField Result

// AssetPair is an entry of /public/AssetPairs, keyed by the pair name: the internal name
// (XXBTZUSD) by default, or the display name (BTC/USD) with AssetVersionDisplay.
//
// AltName (XBTUSD) and WSName (XBT/USD) do not change with the asset version. Note that WSName
// is the WebSocket **v1** name: WebSocket v2 uses the display name, BTC/USD.
type AssetPair struct {
	AltName           string           `json:"altname"`
	WSName            string           `json:"wsname"`
	AssetClassBase    string           `json:"aclass_base"`
	Base              string           `json:"base"`
	AssetClassQuote   string           `json:"aclass_quote"`
	Quote             string           `json:"quote"`
	PairDecimals      int              `json:"pair_decimals"`
	CostDecimals      int              `json:"cost_decimals"`
	LotDecimals       int              `json:"lot_decimals"`
	LotMultiplier     int              `json:"lot_multiplier"`
	LeverageBuy       []int            `json:"leverage_buy"`
	LeverageSell      []int            `json:"leverage_sell"`
	FeeVolumeCurrency string           `json:"fee_volume_currency"`
	MarginCall        int              `json:"margin_call"`
	MarginStop        int              `json:"margin_stop"`
	OrderMin          fixedpoint.Value `json:"ordermin"`
	CostMin           fixedpoint.Value `json:"costmin"`
	TickSize          fixedpoint.Value `json:"tick_size"`

	// Status is one of online, cancel_only, post_only, limit_only, reduce_only.
	Status string `json:"status"`

	ExecutionVenue string `json:"execution_venue"`
}

//go:generate GetRequest -url "/0/public/AssetPairs" -type GetAssetPairsRequest -responseDataType .AssetPairMap -rateLimiter 1+1/1s
type GetAssetPairsRequest struct {
	client requestgen.APIClient

	// pair is a comma delimited list of pairs, all pairs when omitted.
	pair *string `param:"pair"`

	// assetClassBase filters by the asset class of the base, currency or tokenized_asset.
	assetClassBase *string `param:"aclass_base"`

	assetVersion *AssetVersion `param:"assetVersion"`
}

func (c *RestClient) NewGetAssetPairsRequest() *GetAssetPairsRequest {
	return &GetAssetPairsRequest{client: c}
}

// AssetPairMap is keyed by the pair name.
type AssetPairMap map[string]AssetPair
