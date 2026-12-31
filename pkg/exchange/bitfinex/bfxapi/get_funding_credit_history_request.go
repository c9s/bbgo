package bfxapi

import (
	"time"

	"github.com/c9s/requestgen"
)

// GetFundingCreditHistoryRequest queries the closed funding credits, the funds that were used in positions.
// The exchange only keeps the last 3 days.
// API: https://docs.bitfinex.com/reference/rest-auth-funding-credits-hist
//
//go:generate requestgen -type GetFundingCreditHistoryRequest -method POST -url "/v2/auth/r/funding/credits/:symbol/hist" -responseType []FundingLoan -rateLimiter 5+90/60s
type GetFundingCreditHistoryRequest struct {
	client requestgen.AuthenticatedAPIClient

	symbol string     `param:"symbol,slug,required"` // funding symbol (e.g., "fUSD")
	start  *time.Time `param:"start,milliseconds"`
	end    *time.Time `param:"end,milliseconds"`
	limit  *int       `param:"limit"` // 50 by default, max 500
}

// NewGetFundingCreditHistoryRequest creates a new GetFundingCreditHistoryRequest.
func (c *FundingService) NewGetFundingCreditHistoryRequest() *GetFundingCreditHistoryRequest {
	return &GetFundingCreditHistoryRequest{client: c}
}
