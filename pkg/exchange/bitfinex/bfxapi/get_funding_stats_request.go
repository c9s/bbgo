package bfxapi

import (
	"time"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// FundingStats is an entry of the public funding statistics
type FundingStats struct {
	Time types.MillisecondTimestamp
	_    any
	_    any

	// FRR is 1/365 of the daily Flash Return Rate, see DailyFRR
	FRR           fixedpoint.Value
	AveragePeriod fixedpoint.Value // in days
	_             any
	_             any

	// FundingAmount is the total funding provided, FundingAmountUsed is the part used in positions
	FundingAmount     fixedpoint.Value
	FundingAmountUsed fixedpoint.Value
	_                 any
	_                 any

	// FundingBelowThreshold is the sum of the open funding offers below 0.75%
	FundingBelowThreshold fixedpoint.Value
}

// DailyFRR returns the Flash Return Rate per day, the unit of the rates of the offers and the ticker.
// FRR has only 2 or 3 significant digits, so FundingTicker.FRR is more precise.
func (s *FundingStats) DailyFRR() fixedpoint.Value {
	return s.FRR.Mul(fixedpoint.NewFromInt(365))
}

// UnmarshalJSON parses the JSON array into the FundingStats struct fields.
func (s *FundingStats) UnmarshalJSON(data []byte) error {
	return parseJsonArray(data, s, 0)
}

// GetFundingStatsRequest queries the public funding statistics, the newest first.
// API: https://docs.bitfinex.com/reference/rest-public-funding-stats
//
//go:generate requestgen -type GetFundingStatsRequest -method GET -url "/v2/funding/stats/:symbol/hist" -responseType []FundingStats
type GetFundingStatsRequest struct {
	client requestgen.APIClient

	symbol string     `param:"symbol,slug,required"` // funding symbol (e.g., "fUSD")
	start  *time.Time `param:"start,milliseconds"`
	end    *time.Time `param:"end,milliseconds"`
	limit  *int       `param:"limit"` // max 250
}

// NewGetFundingStatsRequest creates a new GetFundingStatsRequest.
func (c *FundingService) NewGetFundingStatsRequest() *GetFundingStatsRequest {
	return &GetFundingStatsRequest{client: c}
}
