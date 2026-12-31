package bfxapi

import (
	"github.com/c9s/requestgen"
)

// GetFundingCreditsRequest queries the active funding credits: the funds provided that are used in active positions.
// API: https://docs.bitfinex.com/reference/rest-auth-funding-credits
//
//go:generate requestgen -type GetFundingCreditsRequest -method POST -url "/v2/auth/r/funding/credits/:symbol" -responseType []FundingLoan
type GetFundingCreditsRequest struct {
	client requestgen.AuthenticatedAPIClient

	symbol string `param:"symbol,slug"` // funding symbol (e.g., "fUSD")
}

// NewGetFundingCreditsRequest creates a new GetFundingCreditsRequest instance.
func (c *FundingService) NewGetFundingCreditsRequest() *GetFundingCreditsRequest {
	return &GetFundingCreditsRequest{client: c}
}
