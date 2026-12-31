package bfxapi

import (
	"github.com/c9s/requestgen"
)

// FundingType is the type of the funding taken
type FundingType string

const (
	// FundingTypeCredit is the funding used in a position
	FundingTypeCredit FundingType = "credit"

	// FundingTypeLoan is the funding not used in a position
	FundingTypeLoan FundingType = "loan"
)

// KeepFundingRequest toggles whether the funding taken is kept. The IDs come from the funding loans and credits.
// API: https://docs.bitfinex.com/reference/rest-auth-keep-funding
//
//go:generate requestgen -type KeepFundingRequest -method POST -url "/v2/auth/w/funding/keep" -responseType .FundingNotificationResponse -rateLimiter 5+90/60s
type KeepFundingRequest struct {
	client requestgen.AuthenticatedAPIClient

	fundingType FundingType `param:"type,required"`

	// ids are the loans or the credits to toggle
	ids []int64 `param:"id"`

	// changes sets the status of each ID explicitly, 1 to keep and 0 to not keep. It overrides the toggling of ids.
	changes *map[string]int `param:"changes"`
}

// NewKeepFundingRequest creates a new KeepFundingRequest.
func (c *FundingService) NewKeepFundingRequest() *KeepFundingRequest {
	return &KeepFundingRequest{client: c}
}
