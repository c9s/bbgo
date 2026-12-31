package okexapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

//go:generate -command GetRequest requestgen -method GET -responseType .APIResponse -responseDataField Data
//go:generate -command PostRequest requestgen -method POST -responseType .APIResponse -responseDataField Data

type FundingRate struct {
	InstrumentType string `json:"instType"`
	InstrumentID   string `json:"instId"`

	// FundingRate is the predicted rate of the upcoming settlement at FundingTime
	FundingRate fixedpoint.Value `json:"fundingRate"`

	// NextFundingRate is empty in the current_period method, the only one OKX still supports
	NextFundingRate fixedpoint.Value `json:"nextFundingRate"`

	// FundingTime is the time of the upcoming settlement
	FundingTime types.MillisecondTimestamp `json:"fundingTime"`

	// NextFundingTime is the time of the settlement after FundingTime.
	// The difference between the two is the funding interval.
	NextFundingTime types.MillisecondTimestamp `json:"nextFundingTime"`

	Timestamp types.MillisecondTimestamp `json:"ts"`
}

//go:generate GetRequest -url "/api/v5/public/funding-rate" -type GetFundingRateRequest -responseDataType []FundingRate -rateLimiter 1+10/2s
type GetFundingRateRequest struct {
	client requestgen.APIClient

	instrumentID string `param:"instId,query,required"`
}

func (c *RestClient) NewGetFundingRateRequest() *GetFundingRateRequest {
	return &GetFundingRateRequest{
		client: c,
	}
}
