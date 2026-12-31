package bfxapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// RawFundingBookEntry is a single offer or bid in the raw funding book
type RawFundingBookEntry struct {
	OfferID int64
	Period  int
	Rate    fixedpoint.Value // daily rate

	// Amount is positive for the offers of the lenders, and negative for the bids of the borrowers
	Amount fixedpoint.Value
}

// UnmarshalJSON parses the JSON array into the RawFundingBookEntry struct fields.
func (e *RawFundingBookEntry) UnmarshalJSON(data []byte) error {
	return parseJsonArray(data, e, 0)
}

// GetRawFundingBookRequest queries the raw (R0) funding book, the bids first.
// GetBookRequest returns the book aggregated by rate and period.
// API: https://docs.bitfinex.com/reference/rest-public-book
//
//go:generate requestgen -type GetRawFundingBookRequest -method GET -url "/v2/book/:symbol/R0" -responseType []RawFundingBookEntry -rateLimiter 5+240/60s
type GetRawFundingBookRequest struct {
	client requestgen.APIClient

	symbol string `param:"symbol,slug,required"` // funding symbol (e.g., "fUSD")
	length *int   `param:"len"`                  // entries per side: 1, 25 (default), 100 or 250
}

// NewGetRawFundingBookRequest creates a new GetRawFundingBookRequest.
func (c *FundingService) NewGetRawFundingBookRequest() *GetRawFundingBookRequest {
	return &GetRawFundingBookRequest{client: c}
}
