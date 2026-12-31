package bfxapi

import (
	"time"

	"github.com/c9s/requestgen"
)

// GetFundingOfferHistoryBySymbolRequest queries the closed funding offers of a currency.
// API: https://docs.bitfinex.com/reference/rest-auth-funding-offers-hist
//
//go:generate requestgen -type GetFundingOfferHistoryBySymbolRequest -method POST -url "/v2/auth/r/funding/offers/:symbol/hist" -responseType []FundingOffer -rateLimiter 5+90/60s
type GetFundingOfferHistoryBySymbolRequest struct {
	client requestgen.AuthenticatedAPIClient

	symbol string     `param:"symbol,slug,required"` // funding symbol (e.g., "fUSD")
	start  *time.Time `param:"start,milliseconds"`
	end    *time.Time `param:"end,milliseconds"`
	limit  *int       `param:"limit"` // 50 by default, max 500
}

// NewGetFundingOfferHistoryBySymbolRequest creates a new GetFundingOfferHistoryBySymbolRequest.
func (c *FundingService) NewGetFundingOfferHistoryBySymbolRequest() *GetFundingOfferHistoryBySymbolRequest {
	return &GetFundingOfferHistoryBySymbolRequest{client: c}
}
