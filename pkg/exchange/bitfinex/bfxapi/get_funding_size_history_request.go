package bfxapi

import (
	"time"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// FundingSizeKey returns the key of the total active funding, symbol is a funding symbol like fUSD
func FundingSizeKey(symbol string) string {
	return "funding.size:1m:" + symbol
}

// CreditsSizeKey returns the key of the total funding used in positions
func CreditsSizeKey(symbol string) string {
	return "credits.size:1m:" + symbol
}

// CreditsSizeByPairKey returns the key of the total funding used in the positions of a pair like tBTCUSD
func CreditsSizeByPairKey(symbol, pair string) string {
	return "credits.size.sym:1m:" + symbol + ":" + pair
}

// FundingSize is the amount of the funding at a time
type FundingSize struct {
	Time   types.MillisecondTimestamp
	Amount fixedpoint.Value
}

// UnmarshalJSON parses the JSON array into the FundingSize struct fields.
func (s *FundingSize) UnmarshalJSON(data []byte) error {
	return parseJsonArray(data, s, 0)
}

// GetFundingSizeHistoryRequest queries the funding part of the public stats.
// API: https://docs.bitfinex.com/reference/rest-public-stats
//
//go:generate requestgen -type GetFundingSizeHistoryRequest -method GET -url "/v2/stats1/:key/hist" -responseType []FundingSize -rateLimiter 1+15/60s
type GetFundingSizeHistoryRequest struct {
	client requestgen.APIClient

	// key is one of FundingSizeKey, CreditsSizeKey and CreditsSizeByPairKey
	key   string     `param:"key,slug,required"`
	start *time.Time `param:"start,milliseconds"`
	end   *time.Time `param:"end,milliseconds"`
	limit *int       `param:"limit"` // 120 by default, max 10000
	sort  *int       `param:"sort"`  // 1 for ascending, -1 for descending (default)
}

// NewGetFundingSizeHistoryRequest creates a new GetFundingSizeHistoryRequest.
func (c *FundingService) NewGetFundingSizeHistoryRequest() *GetFundingSizeHistoryRequest {
	return &GetFundingSizeHistoryRequest{client: c}
}
