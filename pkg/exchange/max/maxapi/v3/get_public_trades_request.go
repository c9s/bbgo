package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"time"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// PublicTrade is a trade from the public trade list. Side is the maker's side.
type PublicTrade struct {
	ID         uint64                     `json:"id"`
	Price      fixedpoint.Value           `json:"price"`
	Volume     fixedpoint.Value           `json:"volume"`
	Funds      fixedpoint.Value           `json:"funds"`
	Market     string                     `json:"market"`
	Side       string                     `json:"side"`
	IsRPITrade bool                       `json:"is_rpi_trade"`
	CreatedAt  types.MillisecondTimestamp `json:"created_at"`
}

// GetPublicTradesRequest returns the recent trades of a market, newest first.
//
//go:generate GetRequest -url "/api/v3/trades" -type GetPublicTradesRequest -responseType []PublicTrade
type GetPublicTradesRequest struct {
	client requestgen.APIClient

	market string `param:"market,required"`

	// timestamp returns trades created at or before it.
	timestamp *time.Time `param:"timestamp,milliseconds"`

	// limit is 1~1000, 50 by default.
	limit *int `param:"limit"`
}

func (c *Client) NewGetPublicTradesRequest(market string) *GetPublicTradesRequest {
	return &GetPublicTradesRequest{client: c, market: market}
}
