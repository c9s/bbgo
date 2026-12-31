package bfxapi

import (
	"time"

	"github.com/c9s/requestgen"
)

// GetFundingTradeHistoryRequest represents a Bitfinex funding trade history request.
// API: https://docs.bitfinex.com/reference/rest-auth-funding-trades-hist
//
//go:generate requestgen -type GetFundingTradeHistoryRequest -method POST -url "/v2/auth/r/funding/trades/:symbol/hist" -responseType []FundingTrade
type GetFundingTradeHistoryRequest struct {
	client requestgen.AuthenticatedAPIClient

	symbol string `param:"symbol,slug"` // The symbol for which to retrieve funding trade history, e.g., "fUSD" for USD funding trades.

	start *time.Time `param:"start,milliseconds"`
	end   *time.Time `param:"end,milliseconds"`
	limit *int       `param:"limit"` // 25 by default, max 10000
	sort  *int       `param:"sort"`  // 1 for ascending, -1 for descending (default)
}

// NewGetFundingTradeHistoryRequest creates a new GetFundingTradeHistoryRequest.
func (c *FundingService) NewGetFundingTradeHistoryRequest() *GetFundingTradeHistoryRequest {
	return &GetFundingTradeHistoryRequest{client: c}
}
