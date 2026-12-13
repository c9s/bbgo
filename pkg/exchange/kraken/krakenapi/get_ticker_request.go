package krakenapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

//go:generate -command GetRequest requestgen -method GET -responseType .APIResponse -responseDataField Result

// Ticker is an entry of /public/Ticker. Every field but Open is an array:
//
//	a: ask [<price>, <whole lot volume>, <lot volume>]
//	b: bid [<price>, <whole lot volume>, <lot volume>]
//	c: last trade closed [<price>, <lot volume>]
//	v, p, t, l, h: [<today>, <last 24 hours>]
type Ticker struct {
	Ask             []fixedpoint.Value `json:"a"`
	Bid             []fixedpoint.Value `json:"b"`
	LastTradeClosed []fixedpoint.Value `json:"c"`
	Volume          []fixedpoint.Value `json:"v"`
	VWAP            []fixedpoint.Value `json:"p"`
	NumberOfTrades  []int64            `json:"t"`
	Low             []fixedpoint.Value `json:"l"`
	High            []fixedpoint.Value `json:"h"`
	Open            fixedpoint.Value   `json:"o"`
}

//go:generate GetRequest -url "/0/public/Ticker" -type GetTickerRequest -responseDataType .TickerMap -rateLimiter 1+1/1s
type GetTickerRequest struct {
	client requestgen.APIClient

	// pair is a comma delimited list of pairs, all tradeable pairs when omitted.
	pair *string `param:"pair"`

	assetVersion *AssetVersion `param:"assetVersion"`
}

func (c *RestClient) NewGetTickerRequest() *GetTickerRequest {
	return &GetTickerRequest{client: c}
}

// TickerMap is keyed by the pair name.
type TickerMap map[string]Ticker
