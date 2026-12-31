package bfxapi

import (
	"encoding/json"

	"github.com/c9s/requestgen"
)

// FundingTickerResponse is the ticker of one funding symbol, the exchange doesn't return the symbol in it.
type FundingTickerResponse struct {
	FundingTicker
}

// UnmarshalJSON parses the ticker, which has the first trade time after the fields of FundingTicker.
func (r *FundingTickerResponse) UnmarshalJSON(data []byte) error {
	var raws []json.RawMessage
	if err := json.Unmarshal(data, &raws); err != nil {
		return err
	}

	return parseRawArray(raws[:min(len(raws), fundingTickerFields)], &r.FundingTicker, 1)
}

// GetFundingTickerRequest queries the ticker of a funding symbol. GetTickerRequest is for the trading pairs.
// API: https://docs.bitfinex.com/reference/rest-public-ticker
//
//go:generate requestgen -type GetFundingTickerRequest -method GET -url "/v2/ticker/:symbol" -responseType .FundingTickerResponse -rateLimiter 5+90/60s
type GetFundingTickerRequest struct {
	client requestgen.APIClient

	symbol string `param:"symbol,slug,required"` // funding symbol (e.g., "fUSD")
}

// NewGetFundingTickerRequest creates a new GetFundingTickerRequest.
func (c *FundingService) NewGetFundingTickerRequest() *GetFundingTickerRequest {
	return &GetFundingTickerRequest{client: c}
}
