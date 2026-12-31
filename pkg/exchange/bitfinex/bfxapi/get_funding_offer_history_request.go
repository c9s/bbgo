// Package bfxapi implements Bitfinex API integration.
package bfxapi

import (
	"time"

	"github.com/c9s/requestgen"
)

// GetFundingOfferHistoryRequest queries the closed funding offers of all currencies.
// API: https://docs.bitfinex.com/reference/rest-auth-funding-offers-hist
//
//go:generate requestgen -type GetFundingOfferHistoryRequest -method POST -url "/v2/auth/r/funding/offers/hist" -responseType []FundingOffer
type GetFundingOfferHistoryRequest struct {
	client requestgen.AuthenticatedAPIClient

	start *time.Time `param:"start,milliseconds"`
	end   *time.Time `param:"end,milliseconds"`
	limit *int       `param:"limit"` // 50 by default, max 500
}

// NewGetFundingOfferHistoryRequest creates a new GetFundingOfferHistoryRequest.
func (c *FundingService) NewGetFundingOfferHistoryRequest() *GetFundingOfferHistoryRequest {
	return &GetFundingOfferHistoryRequest{client: c}
}
