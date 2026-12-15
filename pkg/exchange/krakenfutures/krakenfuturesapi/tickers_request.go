package krakenfuturesapi

import (
	"time"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

//go:generate -command GetRequest requestgen -method GET

// Ticker is an entry of /tickers. The list also holds the indices (in_xbtusd, rr_xbtusd), which
// only carry Symbol, Last and LastTime.
type Ticker struct {
	Symbol   string           `json:"symbol"`
	Pair     string           `json:"pair"`
	Tag      string           `json:"tag"`
	Last     fixedpoint.Value `json:"last"`
	LastTime *time.Time       `json:"lastTime"`
	LastSize fixedpoint.Value `json:"lastSize"`

	Bid     fixedpoint.Value `json:"bid"`
	BidSize fixedpoint.Value `json:"bidSize"`
	Ask     fixedpoint.Value `json:"ask"`
	AskSize fixedpoint.Value `json:"askSize"`

	MarkPrice  fixedpoint.Value `json:"markPrice"`
	IndexPrice fixedpoint.Value `json:"indexPrice"`

	Vol24h       fixedpoint.Value `json:"vol24h"`
	VolumeQuote  fixedpoint.Value `json:"volumeQuote"`
	OpenInterest fixedpoint.Value `json:"openInterest"`
	Open24h      fixedpoint.Value `json:"open24h"`
	High24h      fixedpoint.Value `json:"high24h"`
	Low24h       fixedpoint.Value `json:"low24h"`
	Change24h    fixedpoint.Value `json:"change24h"`

	// FundingRate is absolute, RelativeFundingRate relative to the price; perpetuals only.
	FundingRate                   fixedpoint.Value `json:"fundingRate"`
	FundingRatePrediction         fixedpoint.Value `json:"fundingRatePrediction"`
	RelativeFundingRate           fixedpoint.Value `json:"relativeFundingRate"`
	RelativeFundingRatePrediction fixedpoint.Value `json:"relativeFundingRatePrediction"`

	Suspended bool `json:"suspended"`
	PostOnly  bool `json:"postOnly"`
}

type TickersResponse struct {
	APIResponse
	Tickers []Ticker `json:"tickers"`
}

//go:generate GetRequest -url "/derivatives/api/v3/tickers" -type GetTickersRequest -responseType .TickersResponse -rateLimiter 1+1/1s
type GetTickersRequest struct {
	client requestgen.APIClient
}

func (c *RestClient) NewGetTickersRequest() *GetTickersRequest {
	return &GetTickersRequest{client: c}
}

type TickerResponse struct {
	APIResponse
	Ticker Ticker `json:"ticker"`
}

//go:generate GetRequest -url "/derivatives/api/v3/tickers/:symbol" -type GetTickerRequest -responseType .TickerResponse -rateLimiter 1+1/1s
type GetTickerRequest struct {
	client requestgen.APIClient

	symbol string `param:"symbol,slug,required"`
}

func (c *RestClient) NewGetTickerRequest(symbol string) *GetTickerRequest {
	return &GetTickerRequest{client: c, symbol: symbol}
}
