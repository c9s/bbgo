package bfxapi

import (
	"github.com/c9s/requestgen"
)

// GetFundingLoansRequest queries the active funding loans: the funds provided that are not used in active positions.
// API: https://docs.bitfinex.com/reference/rest-auth-funding-loans
//
//go:generate requestgen -type GetFundingLoansRequest -method POST -url "/v2/auth/r/funding/loans/:symbol" -responseType []FundingLoan
type GetFundingLoansRequest struct {
	client requestgen.AuthenticatedAPIClient

	symbol string `param:"symbol,slug"` // funding symbol (e.g., "fUSD")
}

// NewGetFundingLoansRequest creates a new GetFundingLoansRequest instance.
func (c *FundingService) NewGetFundingLoansRequest() *GetFundingLoansRequest {
	return &GetFundingLoansRequest{client: c}
}
