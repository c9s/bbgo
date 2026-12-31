package bfxapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/types"
)

// CancelAllFundingOffersRequest cancels all the active funding offers.
// The exchange only acknowledges the request, the offers are canceled asynchronously.
// API: https://docs.bitfinex.com/reference/rest-auth-cancel-all-funding-offers
//
//go:generate requestgen -type CancelAllFundingOffersRequest -method POST -url "/v2/auth/w/funding/offer/cancel/all" -responseType .FundingNotificationResponse -rateLimiter 5+90/60s
type CancelAllFundingOffersRequest struct {
	client requestgen.AuthenticatedAPIClient

	// currency is the currency without the "f" prefix, e.g. USD, UST. All currencies are canceled if omitted.
	currency *string `param:"currency"`
}

// NewCancelAllFundingOffersRequest creates a new CancelAllFundingOffersRequest.
func (c *FundingService) NewCancelAllFundingOffersRequest() *CancelAllFundingOffersRequest {
	return &CancelAllFundingOffersRequest{client: c}
}

// FundingNotificationResponse is the response of the funding requests that return only a status and a text.
type FundingNotificationResponse struct {
	Time   types.MillisecondTimestamp
	Type   string // e.g. foc_all-req, fk-req
	_      any
	_      any
	_      any
	_      any
	Status string // e.g. SUCCESS, ERROR, FAILURE
	Text   *string
}

// UnmarshalJSON parses the JSON array into the FundingNotificationResponse struct fields.
func (r *FundingNotificationResponse) UnmarshalJSON(data []byte) error {
	return parseJsonArray(data, r, 0)
}
