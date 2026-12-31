package bfxapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// GetAvailableFundingBalanceRequest queries the balance available for the funding offers.
// API: https://docs.bitfinex.com/reference/rest-auth-calc-order-avail
//
//go:generate requestgen -type GetAvailableFundingBalanceRequest -method POST -url "/v2/auth/calc/order/avail" -responseType .AvailableFundingBalanceResponse -rateLimiter 5+90/60s
type GetAvailableFundingBalanceRequest struct {
	client requestgen.AuthenticatedAPIClient

	symbol      string `param:"symbol,required"` // funding symbol (e.g., "fUSD")
	balanceType string `param:"type,required" validValues:"FUNDING" default:"FUNDING"`
}

// NewGetAvailableFundingBalanceRequest creates a new GetAvailableFundingBalanceRequest.
func (c *FundingService) NewGetAvailableFundingBalanceRequest() *GetAvailableFundingBalanceRequest {
	return &GetAvailableFundingBalanceRequest{client: c}
}

// AvailableFundingBalanceResponse has the balance available for the offers.
type AvailableFundingBalanceResponse struct {
	Amount fixedpoint.Value
}

// UnmarshalJSON parses the JSON array into the AvailableFundingBalanceResponse struct fields.
func (r *AvailableFundingBalanceResponse) UnmarshalJSON(data []byte) error {
	return parseJsonArray(data, r, 0)
}
