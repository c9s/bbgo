package bullishapi

import (
	"github.com/c9s/requestgen"
)

// NonceRange is the range of the command nonces accepted today: the start and the end of the
// UTC day in epoch microseconds.
type NonceRange struct {
	LowerBound uint64 `json:"lowerBound"`
	UpperBound uint64 `json:"upperBound"`
}

//go:generate requestgen -method GET -url "/trading-api/v1/nonce" -type GetNonceRequest -responseType .NonceRange
type GetNonceRequest struct {
	client requestgen.APIClient
}

func (c *RestClient) NewGetNonceRequest() *GetNonceRequest {
	return &GetNonceRequest{client: c}
}
