package krakenapi

import (
	"github.com/c9s/requestgen"
)

//go:generate -command GetRequest requestgen -method GET -responseType .APIResponse -responseDataField Result

type ServerTime struct {
	UnixTime int64  `json:"unixtime"`
	RFC1123  string `json:"rfc1123"`
}

//go:generate GetRequest -url "/0/public/Time" -type GetServerTimeRequest -responseDataType .ServerTime -rateLimiter 1+1/1s
type GetServerTimeRequest struct {
	client requestgen.APIClient
}

func (c *RestClient) NewGetServerTimeRequest() *GetServerTimeRequest {
	return &GetServerTimeRequest{client: c}
}
