package bullishapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/types"
)

type ServerTime struct {
	Datetime  string                     `json:"datetime"`
	Timestamp types.MillisecondTimestamp `json:"timestamp"`
}

//go:generate requestgen -method GET -url "/trading-api/v1/time" -type GetTimeRequest -responseType .ServerTime
type GetTimeRequest struct {
	client requestgen.APIClient
}

func (c *RestClient) NewGetTimeRequest() *GetTimeRequest {
	return &GetTimeRequest{client: c}
}
