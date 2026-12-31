package bfxapi

import (
	"time"

	"github.com/c9s/requestgen"
)

// GetFundingLoanHistoryRequest queries the closed funding loans, the funds that were not used in positions.
// The exchange only keeps the last 3 days.
// API: https://docs.bitfinex.com/reference/rest-auth-funding-loans-hist
//
//go:generate requestgen -type GetFundingLoanHistoryRequest -method POST -url "/v2/auth/r/funding/loans/:symbol/hist" -responseType []FundingLoan -rateLimiter 5+90/60s
type GetFundingLoanHistoryRequest struct {
	client requestgen.AuthenticatedAPIClient

	symbol string     `param:"symbol,slug,required"` // funding symbol (e.g., "fUSD")
	start  *time.Time `param:"start,milliseconds"`
	end    *time.Time `param:"end,milliseconds"`
	limit  *int       `param:"limit"` // 50 by default, max 500
}

// NewGetFundingLoanHistoryRequest creates a new GetFundingLoanHistoryRequest.
func (c *FundingService) NewGetFundingLoanHistoryRequest() *GetFundingLoanHistoryRequest {
	return &GetFundingLoanHistoryRequest{client: c}
}
